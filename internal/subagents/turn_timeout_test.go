package subagents

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
)

func TestTimeoutToolValidationAndPersistence(t *testing.T) {
	env := newTestEnv(t, presets.Preset{Name: "worker", Agent: "claude", Model: "opus", Description: "Timeout test"}, nil, time.Minute)
	s := env.server
	for _, field := range []string{"", ",\"timeout_seconds\":0", ",\"timeout_seconds\":-1", ",\"timeout_seconds\":86401", ",\"timeout_seconds\":1.5", ",\"timeout_seconds\":null", ",\"timeout_seconds\":\"5\""} {
		if _, err := s.call("StartExternalSubagent", json.RawMessage(`{"description":"test","prompt":"run","model":"worker"`+field+"}")); err == nil || !strings.Contains(err.Error(), "timeout_seconds") {
			t.Fatalf("StartExternalSubagent with %q: %v", field, err)
		}
	}
	if len(s.agents) != 0 {
		t.Fatal("invalid starts registered an agent")
	}
	if _, err := s.call("StartExternalSubagent", json.RawMessage(`{"description":"test","prompt":"run","model":"worker","name":"timeout","timeout_seconds":86400,"run_in_background":false}`)); err != nil {
		t.Fatal(err)
	}
	var a *ExternalSubagentState
	for _, agent := range s.agents {
		if agent.Name == "timeout" {
			a = agent
		}
	}
	assertTimeoutMeta(t, a.Dir, MaxTurnTimeoutSeconds)
	for _, value := range []string{"0", "-1", "86401", "1.5", "null", `"5"`} {
		if _, err := s.call("SendExternalSubagentMessage", json.RawMessage(`{"to":"timeout","message":"run","timeout_seconds":`+value+"}")); err == nil || !strings.Contains(err.Error(), "timeout_seconds") {
			t.Fatalf("SendExternalSubagentMessage with %q: %v", value, err)
		}
	}
	if _, err := s.call("SendExternalSubagentMessage", json.RawMessage(`{"to":"timeout","message":"override","timeout_seconds":20}`)); err != nil {
		t.Fatal(err)
	}
	waitForReports(t, a.Dir, 2)
	assertTimeoutMeta(t, a.Dir, 20)

	env.mu.Lock()
	first := env.daemons[0]
	env.mu.Unlock()
	// Exercise the MCP entry points with the same status stored by the
	// timeout state machine, including after the daemon is replaced.
	first.mu.Lock()
	first.appendReportLocked(Event{Status: "timed_out", Report: "partial output"})
	first.mu.Unlock()
	if _, err := s.call("TrimExternalSubagent", json.RawMessage(`{"task_id":"timeout"}`)); err != nil {
		t.Fatalf("trim after timed_out: %v", err)
	}
	first.shutdown()
	waitForDaemonStopped(t, a.Socket)
	if _, err := s.call("SendExternalSubagentMessage", json.RawMessage(`{"to":"timeout","message":"cold resume"}`)); err != nil {
		t.Fatal(err)
	}
	reports := waitForReports(t, a.Dir, 4)
	if reports[3].Status != "completed" {
		t.Fatalf("cold resume after timed_out: %+v", reports[3])
	}
	env.mu.Lock()
	restarted := env.daemons[1]
	env.mu.Unlock()
	restarted.mu.Lock()
	got := restarted.agent.TimeoutSeconds
	restarted.mu.Unlock()
	if got != 20 {
		t.Fatalf("restarted daemon loaded timeout_seconds = %d, want 20", got)
	}
	assertTimeoutMeta(t, a.Dir, 20)
}

func assertTimeoutMeta(t *testing.T, dir string, want int64) {
	t.Helper()
	meta, err := ReadMeta(dir)
	if err != nil || meta.TimeoutSeconds != want {
		t.Fatalf("stored timeout_seconds = %d, err = %v, want %d", meta.TimeoutSeconds, err, want)
	}
}

type timeoutTestSession struct {
	started        chan string
	result         chan headless.TurnResult
	steers         chan string
	cancels        chan struct{}
	exited         chan struct{}
	cancelRelease  <-chan struct{}
	cancelErr      error
	readyRelease   <-chan struct{}
	startRelease   <-chan struct{}
	lateResult     bool
	lateRelease    <-chan struct{}
	lateNative     headless.TurnResult
	steerRelease   <-chan struct{}
	steerBlockText string
}

func (s *timeoutTestSession) Start(context.Context) (string, error) {
	if s.startRelease != nil {
		select {
		case <-s.startRelease:
		case <-s.exited:
			return "", headless.ErrExited
		}
	}
	return "native-session", nil
}

func (s *timeoutTestSession) Turn(_ context.Context, prompt string, ready func()) (headless.TurnResult, error) {
	s.started <- prompt
	if s.readyRelease != nil {
		select {
		case <-s.readyRelease:
		case <-s.exited:
			return headless.TurnResult{}, headless.ErrExited
		}
	}
	ready()
	select {
	case result := <-s.result:
		return result, nil
	case <-s.exited:
		if s.lateResult {
			if s.lateRelease != nil {
				<-s.lateRelease
				return s.lateNative, nil
			}
			return headless.TurnResult{Completed: true, Text: "late result"}, nil
		}
		return headless.TurnResult{}, headless.ErrExited
	}
}

func (s *timeoutTestSession) Steer(_ context.Context, message string) (string, error) {
	s.steers <- message
	if s.steerRelease != nil && strings.Contains(message, s.steerBlockText) {
		<-s.steerRelease
		return headless.Idle, nil
	}
	return headless.Steered, nil
}

func (s *timeoutTestSession) Cancel() error {
	s.cancels <- struct{}{}
	if s.cancelRelease != nil {
		select {
		case <-s.cancelRelease:
		case <-s.exited:
		}
	}
	return s.cancelErr
}

func newTimeoutTestDaemon(t *testing.T, timeout int64, cancelRelease <-chan struct{}) (*Daemon, *timeoutTestSession, func()) {
	t.Helper()
	s := &timeoutTestSession{
		started: make(chan string, 8), result: make(chan headless.TurnResult),
		steers: make(chan string, 8), cancels: make(chan struct{}, 8),
		exited: make(chan struct{}), cancelRelease: cancelRelease,
	}
	kill := sync.OnceFunc(func() { close(s.exited) })
	proc := &nativeProc{
		stream: runtime.NewPipeStream(nil, strings.NewReader(""), nil, kill, func() error { return nil }),
		done:   make(chan struct{}),
	}
	meta := AgentMeta{ID: "ax-timeout", Session: "native-session", TimeoutSeconds: timeout}
	d := &Daemon{
		Dir: t.TempDir(), Linger: time.Minute, ForceKillGrace: 200 * time.Millisecond,
		meta: meta, agent: &ExternalSubagentState{ID: meta.ID, Session: meta.Session, TimeoutSeconds: timeout},
		exec: &headlessState{session: s}, proc: proc, quit: make(chan struct{}),
	}
	go func() {
		<-s.exited
		d.procExit(proc, "test native process")
	}()
	cleanup := func() {
		d.mu.Lock()
		d.stopping = true
		d.disarmTurnLocked()
		if d.linger != nil {
			d.linger.Stop()
		}
		d.mu.Unlock()
		kill()
		<-proc.done
	}
	return d, s, cleanup
}

func expectTimeoutSend(t *testing.T, d *Daemon, message, delivery, want string, timeout *int64) {
	t.Helper()
	if got := d.send(message, delivery, timeout); got.Error != "" || got.Disposition != want {
		t.Fatalf("send %q = %+v, want %s", message, got, want)
	}
}

func expectTimeoutReport(t *testing.T, d *Daemon, status, partial string, count int) *Event {
	t.Helper()
	synctest.Wait()
	events := readAllEvents(d.Dir)
	if len(events) != count || events[count-1].Status != status || events[count-1].Report != partial {
		t.Fatalf("reports = %+v, last = %+v, want %d reports ending in %s (%q)", events, LastReport(d.Dir), count, status, partial)
	}
	return events[count-1]
}

func expectTimeoutSteer(t *testing.T, s *timeoutTestSession, contains string) {
	t.Helper()
	select {
	case message := <-s.steers:
		if !strings.HasPrefix(message, steerPrefix) || !strings.Contains(message, contains) {
			t.Fatalf("steer = %q, want framed steer containing %q", message, contains)
		}
	default:
		t.Fatalf("no steer containing %q", contains)
	}
}

func expectNoTimeoutActions(t *testing.T, s *timeoutTestSession) {
	t.Helper()
	synctest.Wait()
	select {
	case steer := <-s.steers:
		t.Fatalf("unexpected steer %q", steer)
	case <-s.cancels:
		t.Fatal("unexpected cancel")
	case <-s.exited:
		t.Fatal("unexpected process kill")
	default:
	}
}

func TestTurnTimeoutCompletesBeforeCancel(t *testing.T) {
	for _, tt := range []struct {
		name    string
		at      time.Duration
		steered bool
	}{
		{name: "before warning", at: 700 * time.Millisecond},
		{name: "after warning", at: 900 * time.Millisecond, steered: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
				defer cleanup()
				expectTimeoutSend(t, d, "run", "steer", "started", nil)
				time.Sleep(tt.at)
				synctest.Wait()
				if tt.steered {
					expectTimeoutSteer(t, s, "0.2 seconds remaining out of 1 seconds")
				}
				expectNoTimeoutActions(t, s)
				s.result <- headless.TurnResult{Completed: true, Text: "done"}
				expectTimeoutReport(t, d, "completed", "done", 1)
				time.Sleep(2 * time.Second)
				expectNoTimeoutActions(t, s)
			})
		})
	}
}

func TestTurnTimeoutGracefulCancelCanResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
		defer cleanup()
		proc := d.proc
		expectTimeoutSend(t, d, "first", "steer", "started", nil)
		expectTimeoutSend(t, d, "discard at deadline", "queued", "queued", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		expectTimeoutSteer(t, s, "80%")
		select {
		case <-s.cancels:
		default:
			t.Fatal("deadline did not cancel the turn")
		}
		for _, delivery := range []string{"steer", "queued"} {
			got := d.send("reject during grace", delivery, new(int64(5)))
			if !strings.Contains(got.Error, "retry shortly") || got.Disposition != "" {
				t.Fatalf("send during grace (%s) = %+v", delivery, got)
			}
		}
		if d.agent.TimeoutSeconds != 1 {
			t.Fatal("rejected send changed the timeout")
		}
		s.result <- headless.TurnResult{Cancelled: true, Text: "partial output"}
		report := expectTimeoutReport(t, d, "timed_out", "partial output", 1)
		if !strings.Contains(report.Failure, "Discarded 1 queued message(s)") || !strings.Contains(report.Failure, "SendExternalSubagentMessage") {
			t.Fatalf("timeout reason = %q", report.Failure)
		}
		if status := d.status().State; status != "idle" || d.proc != proc || d.exec.session != s || d.agent.Session != "native-session" {
			t.Fatalf("graceful cancellation did not preserve idle session; status = %q", status)
		}
		server := &Server{}
		if status := server.runState(&ExternalSubagentState{Dir: d.Dir}); status != "idle" {
			t.Fatalf("cold status = %q, want idle", status)
		}
		expectTimeoutSend(t, d, "resume", "steer", "started", nil)
		if first, resumed := <-s.started, <-s.started; first != "first" || resumed != "resume" {
			t.Fatalf("prompts = %q, %q, want first, resume", first, resumed)
		}
		time.Sleep(250 * time.Millisecond)
		expectNoTimeoutActions(t, s)
		s.result <- headless.TurnResult{Completed: true, Text: "resumed"}
		expectTimeoutReport(t, d, "completed", "resumed", 2)
	})
}

func TestTurnTimeoutForceKillsAndReportsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 1, make(chan struct{}))
		defer cleanup()
		s.lateResult = true
		expectTimeoutSend(t, d, "stuck", "steer", "started", nil)
		expectTimeoutSend(t, d, "discard", "queued", "queued", nil)
		time.Sleep(time.Second + 100*time.Millisecond)
		synctest.Wait()
		expectTimeoutSteer(t, s, "80%")
		select {
		case <-s.cancels:
		default:
			t.Fatal("deadline did not cancel the turn")
		}
		expectNoTimeoutActions(t, s)
		time.Sleep(100 * time.Millisecond)
		report := expectTimeoutReport(t, d, "failed", "", 1)
		if !strings.Contains(report.Failure, "0.2-second force-kill grace period") {
			t.Fatalf("force-kill reason = %q", report.Failure)
		}
		select {
		case <-s.exited:
		default:
			t.Fatal("process was not killed")
		}
		select {
		case <-d.quit:
		default:
			t.Fatal("daemon did not shut down")
		}
		if got := d.send("resume", "steer", nil); got.Error == "" {
			t.Fatalf("resume after force-kill accepted: %+v", got)
		}
		expectTimeoutReport(t, d, "failed", "", 1)
	})
}

func TestTurnTimeoutIdleQueuedAndSteerOverrides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
		defer cleanup()
		expectTimeoutSend(t, d, "idle override", "steer", "started", new(int64(2)))
		assertTimeoutMeta(t, d.Dir, 2)
		expectTimeoutSend(t, d, "queued override", "queued", "queued", new(int64(3)))
		expectTimeoutSend(t, d, "queued default", "queued", "queued", nil)
		expectTimeoutSend(t, d, "live steer", "steer", "steered", new(int64(4)))
		expectTimeoutSteer(t, s, "live steer")
		assertTimeoutMeta(t, d.Dir, 4)
		time.Sleep(1600 * time.Millisecond)
		synctest.Wait()
		expectTimeoutSteer(t, s, "out of 2 seconds")
		s.result <- headless.TurnResult{Completed: true, Text: "first"}
		expectTimeoutReport(t, d, "completed", "first", 1)
		assertTimeoutMeta(t, d.Dir, 3)
		time.Sleep(2400 * time.Millisecond)
		synctest.Wait()
		expectTimeoutSteer(t, s, "out of 3 seconds")
		s.result <- headless.TurnResult{Completed: true, Text: "second"}
		expectTimeoutReport(t, d, "completed", "second", 2)
		time.Sleep(2400 * time.Millisecond)
		synctest.Wait()
		expectTimeoutSteer(t, s, "out of 3 seconds")
		s.result <- headless.TurnResult{Completed: true, Text: "third"}
		expectTimeoutReport(t, d, "completed", "third", 3)
		if first, second, third := <-s.started, <-s.started, <-s.started; first != "idle override" || second != "queued override" || third != "queued default" {
			t.Fatalf("queued prompts started out of order: %q, %q, %q", first, second, third)
		}
	})
}

func TestTurnTimeoutGenerationIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		releaseCancel := make(chan struct{})
		d, s, cleanup := newTimeoutTestDaemon(t, 1, releaseCancel)
		defer cleanup()
		expectTimeoutSend(t, d, "first", "steer", "started", nil)
		first := d.turn
		time.Sleep(time.Second)
		synctest.Wait()
		expectTimeoutSteer(t, s, "80%")
		<-s.cancels
		s.result <- headless.TurnResult{Cancelled: true}
		expectTimeoutReport(t, d, "timed_out", "", 1)

		for _, delivery := range []string{"steer", "queued"} {
			if got := d.send("rejected", delivery, new(int64(5))); !strings.Contains(got.Error, "retry shortly") || got.Disposition != "" {
				t.Fatalf("send while previous cancel was pending (%s): %+v", delivery, got)
			}
		}
		close(releaseCancel)
		synctest.Wait()
		if len(s.started) != 1 {
			t.Fatal("a rejected send started after the old cancel returned")
		}
		expectTimeoutSend(t, d, "second", "steer", "started", new(int64(5)))
		// Simulate old callbacks that had already been dispatched when their timers stopped.
		d.steerForTimeout(first, d.exec, 1, 200*time.Millisecond)
		d.cancelForTimeout(first, d.exec)
		d.forceKillForTimeout(first, d.ForceKillGrace)
		time.Sleep(2 * time.Second)
		expectNoTimeoutActions(t, s)
		s.result <- headless.TurnResult{Completed: true, Text: "second"}
		expectTimeoutReport(t, d, "completed", "second", 2)
	})
}

func TestStopAndProcessExitDisarmTurnTimeout(t *testing.T) {
	for _, explicitStop := range []bool{true, false} {
		name, status := "process exit", "failed"
		if explicitStop {
			name, status = "explicit stop", "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
				defer cleanup()
				expectTimeoutSend(t, d, "running", "steer", "started", nil)
				if explicitStop {
					if got := d.stop(true); !got.Cancelled {
						t.Fatalf("stop = %+v, want confirmed cancellation", got)
					}
				} else {
					// Simulate an unexpected native exit without setting stopping.
					d.proc.stream.Kill()
				}
				expectTimeoutReport(t, d, status, "", 1)
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if len(s.steers) != 0 || len(s.cancels) != 0 {
					t.Fatal("timeout action ran after termination")
				}
				if got := d.send("resume", "steer", nil); got.Error == "" {
					t.Fatalf("resume after %s accepted: %+v", name, got)
				}
				expectTimeoutReport(t, d, status, "", 1)
			})
		})
	}
}

func TestTurnDeadlinePreservesNativeResult(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		result       headless.TurnResult
	}{
		{"completed before interrupt took effect", "completed", headless.TurnResult{Completed: true, Text: "normal completion"}},
		{"failed during interrupt", "failed", headless.TurnResult{Text: "partial", Failure: "native backend error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
				defer cleanup()
				expectTimeoutSend(t, d, "first", "steer", "started", nil)
				time.Sleep(time.Second)
				<-s.cancels
				s.result <- tc.result
				report := expectTimeoutReport(t, d, tc.status, tc.result.Text, 1)
				if !strings.Contains(report.Failure, tc.result.Failure) {
					t.Fatalf("lost native failure in %+v", report)
				}
			})
		})
	}
}

func TestTurnDeadlineCoversNativeStartup(t *testing.T) {
	for _, cold := range []bool{false, true} {
		name := "prompt acknowledgement"
		if cold {
			name = "session handshake"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
				defer cleanup()
				if cold {
					s.startRelease = make(chan struct{})
				} else {
					s.readyRelease = make(chan struct{})
				}
				done := make(chan struct{})
				go func() {
					d.mu.Lock()
					d.startHeadlessTurn(d.exec, "waiting", cold)
					d.mu.Unlock()
					close(done)
				}()
				synctest.Wait()
				if state := d.status().State; state != "running" {
					t.Fatalf("status during startup = %s", state)
				}
				time.Sleep(time.Second + d.ForceKillGrace)
				<-done
				expectTimeoutReport(t, d, "failed", "", 1)
				select {
				case <-s.exited:
				default:
					t.Fatal("force-kill did not terminate blocked startup")
				}
				if cold && len(s.started) != 0 {
					t.Fatal("submitted a prompt during a blocked session handshake")
				}
			})
		})
	}
}

func TestExplicitStopDuringPromptAcknowledgement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 5, nil)
		defer cleanup()
		s.readyRelease = make(chan struct{})
		sent := make(chan controlResponse, 1)
		go func() { sent <- d.send("waiting", "steer", nil) }()
		<-s.started
		start := time.Now()
		if got := d.stop(true); !got.Cancelled {
			t.Fatalf("stop during startup = %+v", got)
		}
		<-sent
		if time.Since(start) != 0 {
			t.Fatal("stop waited for the prompt acknowledgement")
		}
		expectTimeoutReport(t, d, "cancelled", "", 1)
	})
}

func TestColdStopClosesTimedOutSession(t *testing.T) {
	dir := t.TempDir()
	a := &ExternalSubagentState{ID: "ax-cold", Dir: dir, Socket: socketPath(dir, "ax-cold")}
	s := &Server{agents: map[string]*ExternalSubagentState{a.ID: a}}
	if err := WriteMeta(dir, AgentMeta{ID: a.ID, Socket: a.Socket}); err != nil {
		t.Fatal(err)
	}
	if _, err := AppendEvent(dir, Event{Kind: "report", Status: "timed_out"}); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"task_id":"ax-cold"}`)
	if out, err := s.callStop(raw); err != nil || !strings.Contains(out, "Report status: cancelled.") {
		t.Fatalf("cold stop: %q, %v", out, err)
	}
	if state := terminalReportState(LastReport(a.Dir)); state != "cancelled" {
		t.Fatalf("cold state = %q, want cancelled", state)
	}
	if out, err := s.callStop(raw); err != nil || !strings.Contains(out, "already ended (cancelled)") {
		t.Fatalf("repeat cold stop: %q, %v", out, err)
	}
	if events := readAllEvents(dir); len(events) != 2 {
		t.Fatalf("cold stop wrote %d events, want 2", len(events))
	}
}

func TestInFlightSteerCannotQueueAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
		defer cleanup()
		release := make(chan struct{})
		s.steerRelease, s.steerBlockText = release, "in-flight send"
		expectTimeoutSend(t, d, "first", "steer", "started", nil)
		sent := make(chan controlResponse, 1)
		go func() { sent <- d.send("in-flight send", "steer", nil) }()
		<-s.steers
		time.Sleep(time.Second)
		<-s.cancels
		s.result <- headless.TurnResult{Cancelled: true}
		expectTimeoutReport(t, d, "timed_out", "", 1)
		close(release)
		if got := <-sent; !strings.Contains(got.Error, "retry shortly") || got.Disposition != "" {
			t.Fatalf("in-flight steer = %+v", got)
		}
		expectTimeoutReport(t, d, "timed_out", "", 1)
		select {
		case prompt := <-s.started:
			if prompt != "first" || len(s.started) != 0 {
				t.Fatalf("unexpected prompts: %q followed by %d more", prompt, len(s.started))
			}
		default:
			t.Fatal("missing first prompt")
		}
	})
}

func TestTimeoutCancelErrorKeepsForceKillAndNativeAttribution(t *testing.T) {
	for _, nativeCancels := range []bool{true, false} {
		name := "force kill"
		if nativeCancels {
			name = "native cancellation"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 1, nil)
				defer cleanup()
				s.cancelErr = errors.New("native cancel failed")
				expectTimeoutSend(t, d, "first", "steer", "started", nil)
				time.Sleep(time.Second)
				<-s.cancels
				synctest.Wait()
				if nativeCancels {
					s.result <- headless.TurnResult{Cancelled: true}
					expectTimeoutReport(t, d, "cancelled", "", 1)
				} else {
					time.Sleep(d.ForceKillGrace)
					report := expectTimeoutReport(t, d, "failed", "", 1)
					if !strings.Contains(report.Failure, "force-kill") {
						t.Fatalf("unexpected report: %+v", report)
					}
				}
			})
		})
	}
}

func TestProcessExitWaitsForNativeTerminalReport(t *testing.T) {
	for _, tc := range []struct {
		status, text string
		result       headless.TurnResult
	}{
		{"completed", "final text", headless.TurnResult{Completed: true, Text: "final text"}},
		{"cancelled", "", headless.TurnResult{Cancelled: true}},
	} {
		t.Run(tc.status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 30, nil)
				defer cleanup()
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				s.lateResult, s.lateRelease, s.lateNative = true, release, tc.result
				proc := d.proc
				expectTimeoutSend(t, d, "first", "steer", "started", nil)
				proc.stream.Kill()
				synctest.Wait()
				if report := LastReport(d.Dir); report != nil {
					t.Fatalf("process exit reported before the adapter returned: %+v", report)
				}
				unblock()
				expectTimeoutReport(t, d, tc.status, tc.text, 1)
				<-proc.done
			})
		})
	}
}

type slowWorktreeRunner struct {
	runtime.Runner
	started chan struct{}
}

func (r slowWorktreeRunner) Execute(ctx context.Context, _ runtime.CommandPlan, _ runtime.ExecuteOptions) (runtime.CommandResult, error) {
	close(r.started)
	<-ctx.Done()
	return runtime.CommandResult{}, ctx.Err()
}

func TestWorktreeSnapshotDoesNotBlockDaemonLock(t *testing.T) {
	for _, exiting := range []bool{false, true} {
		name, want := "native completion", "completed"
		if exiting {
			name, want = "process exit", "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, s, cleanup := newTimeoutTestDaemon(t, 30, nil)
				defer cleanup()
				runner := slowWorktreeRunner{started: make(chan struct{})}
				d.Runner = runner
				d.agent.Worktree = &Worktree{Path: d.Dir}
				d.agent.Cwd = d.Dir
				expectTimeoutSend(t, d, "first", "steer", "started", nil)
				if exiting {
					d.proc.stream.Kill()
				} else {
					s.result <- headless.TurnResult{Completed: true, Text: "final"}
				}
				<-runner.started

				state := make(chan string, 1)
				go func() { state <- d.status().State }()
				synctest.Wait()
				select {
				case got := <-state:
					if got != "running" {
						t.Fatalf("Status during snapshot = %s", got)
					}
				default:
					t.Fatal("Status blocked behind worktree git command")
				}

				start := time.Now()
				if got := d.stop(true); got.Error != "" || !got.Cancelled {
					t.Fatalf("Stop during snapshot = %+v; want cancellation", got)
				}
				if time.Since(start) >= 5*time.Second {
					t.Fatal("Stop waited past the native stop budget")
				}
				reports := readAllEvents(d.Dir)
				if len(reports) == 0 || reports[0].Status != want || !strings.Contains(reports[0].Worktree, "context deadline exceeded") {
					t.Fatalf("missing bounded worktree result with status %s: %+v", want, reports)
				}
			})
		})
	}
}

func TestPendingTimeoutWarningBlocksBothSendModesAfterCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, s, cleanup := newTimeoutTestDaemon(t, 5, nil)
		defer cleanup()
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		s.steerRelease, s.steerBlockText = release, "80%"
		expectTimeoutSend(t, d, "first", "steer", "started", nil)
		time.Sleep(4 * time.Second)
		synctest.Wait()
		expectTimeoutSteer(t, s, "80%")
		s.result <- headless.TurnResult{Completed: true, Text: "finished"}
		expectTimeoutReport(t, d, "completed", "finished", 1)
		for _, delivery := range []string{"steer", "queued"} {
			if got := d.send("reject", delivery, nil); !strings.Contains(got.Error, "still finishing") || got.Disposition != "" {
				t.Fatalf("send while timeout steer is pending (%s): %+v", delivery, got)
			}
		}
		unblock()
		synctest.Wait()
		expectTimeoutSend(t, d, "resume", "steer", "started", nil)
	})
}

func TestInvalidSavedTimeoutCanBeReplacedBySend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, cleanup := newTimeoutTestDaemon(t, MaxTurnTimeoutSeconds+1, nil)
		defer cleanup()
		if got := d.send("no override", "steer", nil); !strings.Contains(got.Error, "invalid saved timeout") || got.Disposition != "" {
			t.Fatalf("send using an invalid saved timeout: %+v", got)
		}
		if got := d.send("invalid override", "steer", new(int64(MaxTurnTimeoutSeconds+1))); !strings.Contains(got.Error, "timeout_seconds") || got.Disposition != "" {
			t.Fatalf("send with invalid override: %+v", got)
		}
		expectTimeoutSend(t, d, "valid override", "steer", "started", new(int64(MaxTurnTimeoutSeconds)))
		assertTimeoutMeta(t, d.Dir, MaxTurnTimeoutSeconds)
	})
}
