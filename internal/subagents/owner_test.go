package subagents

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
)

func TestWatchOwner(t *testing.T) {
	for _, scenario := range []string{"renew", "expired", "deleted", "pid alive", "pid gone"} {
		t.Run(scenario, func(t *testing.T) {
			lease := filepath.Join(t.TempDir(), "owner.lease")
			if err := os.WriteFile(lease, []byte("instance"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SM_SUBAGENT_OWNER_LEASE_TTL", "")
			pid := os.Getpid()
			switch scenario {
			case "renew", "expired":
				old := time.Now().Add(-3 * time.Minute)
				if err := os.Chtimes(lease, old, old); err != nil {
					t.Fatal(err)
				}
				if scenario == "renew" {
					pid = 2147483647 // Only the lease may keep the daemon alive.
					if err := os.Chtimes(lease, time.Now(), time.Now()); err != nil {
						t.Fatal(err)
					}
				}
			case "deleted":
				if err := os.Remove(lease); err != nil {
					t.Fatal(err)
				}
			case "pid alive", "pid gone":
				lease = ""
				if scenario == "pid gone" {
					pid = 2147483647
				}
			}
			t.Setenv("SM_SUBAGENT_OWNER_LEASE", lease)
			d := &Daemon{meta: AgentMeta{OwnerLease: lease, OwnerLeaseID: "instance", OwnerPID: pid}, quit: make(chan struct{})}
			stopped := make(chan struct{})
			go func() { defer close(stopped); d.watchOwner(time.Millisecond) }()
			defer func() { d.shutdown(); <-stopped }()
			if scenario == "renew" || scenario == "pid alive" {
				select {
				case <-d.quit:
					t.Fatal("live owner was reaped")
				case <-time.After(30 * time.Millisecond):
				}
				return
			}
			select {
			case <-d.quit:
			case <-time.After(time.Second):
				t.Fatal("owner loss did not stop daemon")
			}
		})
	}
}

func TestLeaseLossCancelsActiveProcess(t *testing.T) {
	if os.Getenv("SM_TEST_WAIT_FOR_KILL") == "1" {
		time.Sleep(time.Minute)
		return
	}
	lease := filepath.Join(t.TempDir(), "owner.lease")
	t.Setenv("SM_SUBAGENT_OWNER_LEASE", lease)
	t.Setenv("SM_SUBAGENT_OWNER_LEASE_TTL", "40ms")
	if err := os.WriteFile(lease, []byte("instance"), 0600); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := (runtime.ExecRunner{}).StartStream(runtime.CommandPlan{
		Executable: exe, Args: []string{"-test.run=^TestLeaseLossCancelsActiveProcess$"},
		Env: map[string]string{"SM_TEST_WAIT_FOR_KILL": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	proc := &nativeProc{stream: stream, done: make(chan struct{})}
	d := &Daemon{Dir: t.TempDir(), Linger: time.Minute, meta: AgentMeta{OwnerLease: lease, OwnerLeaseID: "instance", OwnerPID: os.Getpid()},
		agent: &ExternalSubagentState{}, proc: proc, running: true, quit: make(chan struct{})}
	go d.procExit(proc, "test")
	go d.watchOwner(5 * time.Millisecond)
	select {
	case <-d.quit:
	case <-time.After(5 * time.Second):
		stream.Kill()
		<-proc.done
		t.Fatal("daemon survived lease expiry")
	}
	report := LastReport(d.Dir)
	if runtime.PidAlive(stream.PID()) || report == nil || report.Status != "cancelled" {
		t.Fatalf("lease expiry left process alive or missed cancellation report: %+v", report)
	}
}

// Start a real daemon process and a native process with a descendant holding
// stdout open. The control response and persisted event both depend on tree teardown.
func TestDaemonLeaseTree(t *testing.T) {
	const helper = "SM_TEST_LEASE_ROLE"
	args := []string{"-test.run=^TestDaemonLeaseTree$"}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("SM_TEST_AGENT_DIR")
	switch os.Getenv(helper) {
	case "daemon":
		runner := &customStreamRunner{start: func(plan runtime.CommandPlan) (*runtime.Stream, error) {
			return (runtime.ExecRunner{}).StartStream(runtime.CommandPlan{Executable: exe, Args: args, Env: map[string]string{helper: "native"}, OwnProcessTree: plan.OwnProcessTree})
		}}
		if err := RunDaemon(&Daemon{Dir: dir, Home: filepath.Dir(dir), Runner: runner}); err != nil {
			t.Fatal(err)
		}
		return
	case "native":
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), helper+"=tool")
		cmd.Stdout = os.Stdout
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		return
	case "tool":
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		if err := os.WriteFile(filepath.Join(dir, "tool-address"), []byte(l.Addr().String()), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	}
	for _, mode := range []string{"stop", "replace"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "agent")
			lease := filepath.Join(home, "owner.lease")
			if err := os.WriteFile(lease, []byte("first"), 0600); err != nil {
				t.Fatal(err)
			}
			no := false
			p := presets.Preset{Name: "worker", Description: "test tree", Agent: "claude", Model: "sonnet", UnifiedConfig: &no}
			if err := presets.Create(home, p); err != nil {
				t.Fatal(err)
			}
			m := AgentMeta{ID: "ax-" + randomID(), Cwd: home, Mode: ModeNormal, Preset: p, OwnerLease: lease, OwnerLeaseID: "first", OwnerPID: os.Getpid()}
			m.Socket = socketPath(dir, m.ID)
			if err := WriteMeta(dir, m); err != nil {
				t.Fatal(err)
			}
			start := func() *exec.Cmd {
				cmd := exec.Command(exe, args...)
				cmd.Env = append(os.Environ(), helper+"=daemon", "SM_TEST_AGENT_DIR="+dir)
				cmd.Stdout = os.Stderr
				cmd.Stderr = os.Stderr
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = cmd.Process.Kill() })
				return cmd
			}
			first := start()
			eventually := func(f func() bool) {
				t.Helper()
				until := time.Now().Add(10 * time.Second)
				for !f() {
					if time.Now().After(until) {
						t.Fatal("timed out waiting for daemon or tool")
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			eventually(func() bool { _, err := controlCall(m.Socket, controlRequest{Op: "status"}); return err == nil })
			// A competing cold start must exit without unlinking the winner's socket.
			contender := start()
			if err := contender.Wait(); err != nil {
				t.Fatal(err)
			}
			if _, err := controlCall(m.Socket, controlRequest{Op: "send", Message: "start", Delivery: "steer"}); err != nil {
				t.Fatal(err)
			}
			var addr string
			eventually(func() bool {
				a, _ := os.ReadFile(filepath.Join(dir, "tool-address"))
				addr = string(a)
				return addr != ""
			})
			conn, err := net.DialTimeout("tcp", addr, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			conn.Close()
			if mode == "replace" {
				if err := writeFileAtomic(lease, []byte("new")); err != nil {
					t.Fatal(err)
				}
			} else if resp, err := controlCall(m.Socket, controlRequest{Op: "stop"}); err != nil || !resp.Cancelled {
				t.Fatalf("stop: %+v %v", resp, err)
			}
			exited := make(chan error, 1)
			go func() { exited <- first.Wait() }()
			select {
			case err := <-exited:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(12 * time.Second):
				t.Fatal("daemon did not exit")
			}
			if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
				c.Close()
				t.Fatal("tool survived")
			}
			if e := LastReport(dir); e == nil || e.Status != "cancelled" || LastEventSeq(dir) != 1 {
				t.Fatalf("expected one cancellation, got %+v", e)
			}
		})
	}
}

func TestDaemonControlAdmission(t *testing.T) {
	for _, mode := range []string{"missing", "empty", "whitespace", "directory", "expired", "replaced", "listen", "long"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			m := AgentMeta{ID: "ax-admit", OwnerLease: filepath.Join(dir, "lease"), OwnerLeaseID: "id", Socket: socketPath(dir, "ax-admit")}
			if mode != "missing" {
				if err := os.WriteFile(m.OwnerLease, []byte("id"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "empty", "whitespace":
				id := ""
				if mode == "whitespace" {
					id = " \n"
				}
				m.OwnerLeaseID = id
				if err := os.WriteFile(m.OwnerLease, []byte(id), 0600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				m.OwnerLease = dir
			case "expired":
				if err := os.Chtimes(m.OwnerLease, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
					t.Fatal(err)
				}
			case "replaced":
				m.OwnerLeaseID = "old"
			case "listen":
				m.Socket = filepath.Join(filepath.Dir(m.Socket), "missing-"+randomID(), "sock")
			case "long":
				m.Socket = strings.Repeat("x", 110)
			}
			if err := WriteMeta(dir, m); err != nil {
				t.Fatal(err)
			}
			if err := RunDaemon(&Daemon{Dir: dir}); err == nil {
				t.Fatal("invalid daemon admitted")
			}
			if _, err := os.Stat(filepath.Join(dir, "daemon.pid")); !os.IsNotExist(err) {
				t.Fatalf("daemon.pid survived: %v", err)
			}
		})
	}
}

func TestDaemonLeaseSessionsRemainIsolated(t *testing.T) {
	home := t.TempDir()
	lease := filepath.Join(home, "owner.lease")
	if err := os.WriteFile(lease, []byte("instance"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SM_SUBAGENT_OWNER_LEASE", lease)
	t.Setenv("SM_SUBAGENT_OWNER_ID", "")
	for _, id := range []string{"one", "two"} {
		meta := AgentMeta{ID: "ax-" + id, OwnerID: id}
		if err := meta.bindLease(); err != nil {
			t.Fatal(err)
		}
		if err := WriteMeta(AgentDir(home, meta.ID), meta); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"one", "two"} {
		t.Setenv("SM_OUTER_OWNER_ID", id)
		s := Server{Home: home}
		if err := s.Serve(context.Background(), strings.NewReader(""), io.Discard); err != nil {
			t.Fatal(err)
		}
		list, err := s.callList(nil)
		if err != nil || !strings.HasPrefix(list, "id=ax-"+id+" ") || strings.Contains(list, "\n") {
			t.Fatalf("session %s restored %q: %v", id, list, err)
		}
	}
}

func TestDaemonLeaseCancellationWriteFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(eventsDir(dir), nil, 0600); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{Dir: dir, agent: &ExternalSubagentState{}, quit: make(chan struct{})}
	d.appendReportLocked(Event{Status: "cancelled"})
	a := &ExternalSubagentState{ID: "ax-fail", Dir: dir, Socket: socketPath(dir, "ax-fail")}
	ln, err := net.Listen("unix", a.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			d.serveConn(c)
		}
	}()
	s := &Server{agents: map[string]*ExternalSubagentState{a.ID: a}}
	result, err := s.callStop([]byte(`{"task_id":"ax-fail"}`))
	if err == nil || !strings.Contains(err.Error(), "events") || result != "" {
		t.Fatalf("stop returned %q, %v", result, err)
	}
	<-d.quit
}

func TestDaemonLeaseRejectsRevokedConnection(t *testing.T) {
	env := newTestEnv(t, presets.Preset{Name: "worker", Agent: "claude", Model: "opus", Description: "Lease admission test"}, nil, time.Minute)
	lease := filepath.Join(env.home, "owner.lease")
	t.Setenv("SM_SUBAGENT_OWNER_LEASE", lease)
	if err := os.WriteFile(lease, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Home: env.home, Cwd: env.cwd}
	if err := s.Serve(context.Background(), strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(lease, []byte("second")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.callStart([]byte(`{"timeout_seconds":60,"description":"test","prompt":"test","model":"worker"}`)); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("revoked connection start: %v", err)
	}
	d := &Daemon{meta: AgentMeta{OwnerLease: lease, OwnerLeaseID: "first"}}
	if response := d.sendAdapterLocked(queuedMessage{text: "resume"}, "steer"); !strings.Contains(response.Error, "replaced") {
		t.Fatalf("revoked daemon send: %+v", response)
	}
}
