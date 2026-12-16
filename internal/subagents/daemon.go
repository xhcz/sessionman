package subagents

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/nativedirs"

	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
)

const DefaultLinger = 60 * time.Second

var errFirstTurnPending = errors.New("ExternalSubagent is starting; retry after the first turn is admitted")

// nativeProc is the one live native-protocol process a daemon owns; adapter-specific state
// (headlessState) hangs off the Daemon beside it.
type nativeProc struct {
	stream   *runtime.Stream
	done     chan struct{}
	turnDone <-chan struct{} // closed once the turn goroutine handles the native result
	exiting  bool
}

// Daemon owns one ExternalSubagent: it holds the live native session, serializes rounds,
// delivers steered and queued messages, and appends the agent's event stream.
type Daemon struct {
	Home           string
	Dir            string
	Runner         runtime.Runner
	Log            io.Writer
	Linger         time.Duration
	ForceKillGrace time.Duration

	mu                  sync.Mutex
	meta                AgentMeta
	agent               *ExternalSubagentState
	proc                *nativeProc
	exec                *headlessState
	procAuth            Auth
	running             bool
	trimming            bool
	stopping            bool
	queue               []queuedMessage
	turn                *turnTimeout
	reportErr           error
	lastStatus          string
	contextTokens       int
	contextNotifiedStep int
	linger              *time.Timer
	quit                chan struct{}
	quitOnce            sync.Once
}

// RunDaemon serves one agent until stop, linger expiry or owner death. It is run by the hidden
// `sm mcp __daemon` command and in-process by tests.
func RunDaemon(d *Daemon) error {
	lock, err := lockDaemon(d.Dir)
	if err != nil || lock == nil {
		return err
	}
	defer lock.Close()
	meta, err := ReadMeta(d.Dir)
	if err != nil {
		return err
	}
	if meta.OwnerLease == "" && os.Getenv("SM_SUBAGENT_OWNER_LEASE") != "" {
		if err := meta.bindLease(); err != nil {
			return err
		}
		if err := WriteMeta(d.Dir, meta); err != nil {
			return err
		}
	}
	if meta.OwnerLease != "" {
		if err := meta.checkLease(leaseTTL()); err != nil {
			return err
		}
	}
	if err := validateSocketPath(meta.Socket); err != nil {
		return err
	}
	if d.Linger == 0 {
		d.Linger = DefaultLinger
	}
	d.meta = meta
	d.agent = &ExternalSubagentState{ID: meta.ID, Name: meta.Name, Option: meta.Preset, Mode: meta.Mode, Cwd: meta.Cwd, Session: meta.Session, NativeID: meta.NativeID, TimeoutSeconds: meta.TimeoutSeconds, Worktree: meta.Worktree}
	d.contextTokens = meta.ContextTokens
	d.contextNotifiedStep = meta.ContextNotifiedStep
	d.quit = make(chan struct{})
	pidPath := filepath.Join(d.Dir, "daemon.pid")
	if err := writeFileAtomic(pidPath, []byte(strconv.Itoa(os.Getpid()))); err != nil {
		return err
	}
	defer os.Remove(pidPath)
	_ = os.Remove(meta.Socket)
	listener, err := net.Listen("unix", meta.Socket)
	if err != nil {
		return fmt.Errorf("daemon control socket %s: %w", meta.Socket, err)
	}
	d.mu.Lock()
	if report := LastReport(d.Dir); report != nil {
		d.lastStatus = report.Status
		d.meta.FirstTurnPending = false
	}
	d.resetLingerLocked()
	d.mu.Unlock()
	go d.watchOwner(5 * time.Second)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go d.serveConn(conn)
		}
	}()
	<-d.quit
	listener.Close()
	d.mu.Lock()
	d.stopping = true
	d.disarmTurnLocked()
	if d.linger != nil {
		d.linger.Stop()
	}
	proc := d.proc
	d.mu.Unlock()
	if proc != nil {
		_ = proc.stream.CloseStdin()
		select {
		case <-proc.done:
		case <-time.After(5 * time.Second):
			proc.stream.Kill()
			select {
			case <-proc.done:
			case <-time.After(2 * time.Second):
				return fmt.Errorf("native process did not exit after kill")
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reportErr
}

func (d *Daemon) shutdown() { d.quitOnce.Do(func() { close(d.quit) }) }

func (d *Daemon) debugf(format string, args ...any) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, "debug daemon "+format+"\n", args...)
	}
}

func pidAlive(pid int) bool {
	if goruntime.GOOS == "windows" {
		return runtime.PidAlive(pid)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	process.Release()
	return err == nil
}

// A file lease lets a durable owner outlive the process that opened MCP.
func (d *Daemon) watchOwner(interval time.Duration) {
	lease := d.meta.OwnerLease
	ttl := leaseTTL()
	if lease != "" {
		interval = min(interval, time.Second, ttl)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-d.quit:
			return
		case <-ticker.C:
			if lease != "" {
				if err := d.meta.checkLease(ttl); err != nil {
					d.debugf("owner lease ended: %v", err)
				} else {
					continue
				}
			} else {
				if pidAlive(d.meta.OwnerPID) {
					continue
				}
				d.debugf("owner pid %d gone; exiting", d.meta.OwnerPID)
			}
			d.stop(false)
			d.shutdown()
			return
		}
	}
}

func (d *Daemon) serveConn(conn net.Conn) {
	defer conn.Close()
	decoder := json.NewDecoder(conn)
	var request controlRequest
	if err := decoder.Decode(&request); err != nil {
		return
	}
	d.debugf("control request op=%s delivery=%s raw message=%s", request.Op, request.Delivery, request.Message)
	var response controlResponse
	exitAfter := false
	switch request.Op {
	case "start":
		response = d.start(request.Message)
	case "send":
		response = d.send(request.Message, request.Delivery, request.TimeoutSeconds)
	case "stop":
		response = d.stop(true)
		exitAfter = response.State != "starting"
	case "status":
		response = d.status()
	case "message":
		response = d.hostMessage(request.Message)
	case "trim":
		response = d.trim()
	default:
		response = controlResponse{Error: fmt.Sprintf("unknown daemon op %q", request.Op)}
	}
	response.OK = response.Error == ""
	data, _ := json.Marshal(response)
	d.debugf("control response raw=%s", string(data))
	_, _ = conn.Write(append(data, '\n'))
	if exitAfter {
		d.shutdown()
	}
}

func (d *Daemon) status() controlResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := "idle"
	switch {
	case d.meta.FirstTurnPending:
		state = "starting"
	case d.running:
		state = "running"
	case d.lastStatus == "failed" || d.lastStatus == "cancelled":
		// A lingering daemon after a failed or cancelled settle still gates resume.
		state = d.lastStatus
	}
	return controlResponse{
		State:                state,
		Seq:                  LastEventSeq(d.Dir),
		ContextTokens:        d.contextTokens,
		OptimalContextTokens: d.agent.Option.EffectiveOptimalContextTokens(),
	}
}

func (d *Daemon) hostMessage(text string) controlResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	seq, err := AppendEvent(d.Dir, Event{Kind: "message", Message: text})
	if err != nil {
		return controlResponse{Error: err.Error()}
	}
	return controlResponse{Seq: seq}
}

// start admits the initial prompt atomically with respect to every control request.
func (d *Daemon) start(message string) controlResponse {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.resetLingerLocked()
	if !d.meta.FirstTurnPending || d.stopping {
		return controlResponse{Error: "ExternalSubagent is no longer awaiting its first turn"}
	}
	d.meta.FirstTurnPending = false
	if err := WriteMeta(d.Dir, d.meta); err != nil {
		d.meta.FirstTurnPending = true
		return controlResponse{Error: err.Error()}
	}
	response := d.sendAdapterLocked(queuedMessage{text: message}, "steer")
	if response.Error != "" && d.lastStatus == "" {
		d.appendReportLocked(Event{Status: "failed", Failure: response.Error})
	}
	return response
}

func (d *Daemon) send(message, delivery string, timeoutSeconds *int64) controlResponse {
	if timeoutSeconds != nil {
		if err := validateTurnTimeout(*timeoutSeconds); err != nil {
			return controlResponse{Error: err.Error()}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.resetLingerLocked()
	return d.sendAdapterLocked(queuedMessage{text: message, timeoutSeconds: timeoutSeconds}, delivery)
}

type queuedMessage struct {
	text           string
	timeoutSeconds *int64
}

func (d *Daemon) sendAdapterLocked(message queuedMessage, delivery string) controlResponse {
	if d.meta.FirstTurnPending {
		return controlResponse{Error: errFirstTurnPending.Error()}
	}
	if d.stopping {
		return controlResponse{Error: "daemon is stopping; no message accepted"}
	}
	if d.trimming {
		return controlResponse{Error: "ExternalSubagent is currently trimming; retry shortly"}
	}
	if d.lastStatus == "failed" || d.lastStatus == "cancelled" {
		return controlResponse{Error: fmt.Sprintf("ExternalSubagent %s cannot resume after %s; session may be incomplete; no new session created", d.agent.ID, d.lastStatus)}
	}
	if msg := d.timeoutSendErrorLocked(); msg != "" {
		return controlResponse{Error: msg}
	}
	if d.proc != nil && d.proc.exiting {
		return controlResponse{Error: "native process is exiting; retry shortly"}
	}
	if err := d.meta.checkLease(leaseTTL()); err != nil {
		return controlResponse{Error: err.Error()}
	}
	starting := !d.running
	if starting {
		if message.timeoutSeconds == nil && d.agent.TimeoutSeconds != 0 {
			if err := validateTurnTimeout(d.agent.TimeoutSeconds); err != nil {
				return controlResponse{Error: fmt.Sprintf("invalid saved timeout: %v; supply timeout_seconds to start a new turn", err)}
			}
		}
		// A new round re-checks the isolation worktree; a live turn already runs inside it.
		if err := checkWorktree(d.agent); err != nil {
			d.appendReportLocked(Event{Status: "failed", Failure: err.Error()})
			return controlResponse{Error: err.Error()}
		}
	}
	response := d.sendHeadlessLocked(message, delivery)
	if response.Error != "" && starting {
		d.appendReportLocked(Event{Status: "failed", Failure: response.Error})
	}
	return response
}

func (d *Daemon) stop(terminateIdle bool) controlResponse {
	d.mu.Lock()
	if terminateIdle && d.meta.FirstTurnPending {
		d.mu.Unlock()
		return controlResponse{State: "starting", Error: errFirstTurnPending.Error()}
	}
	d.stopping = true
	d.queue = nil
	d.disarmTurnLocked()
	hadWork := d.running
	closedIdle := terminateIdle && !hadWork && resumableReport(d.lastStatus)
	if closedIdle {
		d.appendReportLocked(idleCancellationReport())
	}
	var wait chan struct{}
	if d.proc != nil {
		d.proc.stream.Kill()
		wait = d.proc.done
	}
	d.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-time.After(5 * time.Second):
			d.mu.Lock()
			if d.running {
				d.running = false
				d.appendReportLocked(Event{Status: "failed", Failure: "Timed out waiting for native execution to stop"})
			}
			d.mu.Unlock()
			return controlResponse{Error: "timed out waiting for native execution to stop"}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// A native result may have been settling while Stop waited for the process.
	// Close a resumable session in that case as well.
	if d.reportErr == nil && terminateIdle && !closedIdle && resumableReport(d.lastStatus) {
		d.appendReportLocked(idleCancellationReport())
		closedIdle = true
	}
	if d.reportErr != nil {
		return controlResponse{Error: d.reportErr.Error()}
	}
	status := d.lastStatus
	if status == "" {
		status = "idle"
	}
	return controlResponse{HadWork: hadWork, Cancelled: (hadWork || closedIdle) && status == "cancelled", Status: status}
}

func (d *Daemon) resetLingerLocked() {
	if d.linger != nil {
		d.linger.Stop()
	}
	if !d.stopping {
		d.linger = time.AfterFunc(d.Linger, d.lingerExpired)
	}
}

func (d *Daemon) lingerExpired() {
	d.mu.Lock()
	if d.running || d.trimming || len(d.queue) > 0 || d.stopping {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.debugf("linger expired; exiting")
	d.shutdown()
}

// appendReportLocked writes a report event and records the terminal status of the last run.
func (d *Daemon) appendReportLocked(event Event) {
	event.Kind = "report"
	if event.Auth == "" && d.procAuth.Key != "" {
		event.Auth = d.procAuth.String()
	}
	if _, err := AppendEvent(d.Dir, event); err != nil {
		d.reportErr = fmt.Errorf("persist %s report: %w", event.Status, err)
		d.debugf("%v", d.reportErr)
		return
	}
	d.reportErr = nil
	d.lastStatus = event.Status
	d.persistMetaLocked()
}

func (d *Daemon) persistMetaLocked() {
	d.meta.Session = d.agent.Session
	d.meta.NativeID = d.agent.NativeID
	d.meta.ContextTokens = d.contextTokens
	d.meta.ContextNotifiedStep = d.contextNotifiedStep
	if err := WriteMeta(d.Dir, d.meta); err != nil {
		d.debugf("persist meta failed: %v", err)
	}
}

// deliverQueue starts the next round from the oldest queued message after a settle.
func (d *Daemon) deliverQueue() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.trimming {
		return
	}
	defer d.resetLingerLocked()
	if d.lastStatus == "failed" || d.lastStatus == "cancelled" {
		d.queue = nil
	}
	if d.stopping || d.running || len(d.queue) == 0 || d.timeoutCallsPendingLocked() || (d.proc != nil && d.proc.exiting) {
		return
	}
	message := d.queue[0]
	d.queue[0] = queuedMessage{}
	d.queue = d.queue[1:]
	if response := d.sendAdapterLocked(message, "steer"); response.Error != "" {
		if d.lastStatus != "failed" && d.lastStatus != "cancelled" {
			d.appendReportLocked(Event{Status: "failed", Failure: response.Error})
		}
		d.queue = nil
	}
}

// preStartLocked runs the shared pre-round checks before a native process spawn.
func (d *Daemon) preStartLocked() error {
	a := d.agent
	if current, err := presets.Read(d.Home, a.Option.Name); err != nil || !current.Equal(a.Option) {
		return fmt.Errorf("original preset %s changed or was removed before execution; no replacement selected", a.Option.Name)
	}
	return checkWorktree(a)
}

func (d *Daemon) parameterRequest(ad *nativedirs.AgentDirs) (agentparams.Request, error) {
	a := d.agent
	mcp := agentparams.MCPConfig{Servers: map[string]agentparams.MCPServer{}}
	if agentparams.BuiltinMCPEnabled() && d.meta.AxBinary != "" && d.meta.DelegationDepth < MaxDelegationDepth &&
		(a.Option.Agent == "agy" || !nativedirs.HasSessionManMCP(a.Option.Agent, ad)) {
		env := map[string]string{
			"SM_DELEGATION_DEPTH":   strconv.Itoa(d.meta.DelegationDepth + 1),
			"SM_HOST_AGENT_DIR":     d.Dir,
			"SM_SUBAGENT_OWNER_ID":  "subagent-" + d.meta.ID,
			"SM_SUBAGENT_OWNER_PID": strconv.Itoa(os.Getpid()),
		}
		if a.Option.Agent == "agy" {
			env["SM_MCP_CWD"] = a.Cwd
		}
		if home := os.Getenv("SM_SUBAGENT_HOME"); home != "" {
			env["SM_SUBAGENT_HOME"] = home
		}
		mcp.Servers["sessionman"] = agentparams.MCPServer{Command: d.meta.AxBinary, Args: []string{"mcp", "serve"}, Env: env, Builtin: true}
	}
	return agentparams.Resolve(a.Option.Agent, a.Option.Request(), agentparams.Request{
		Cwd: a.Cwd, Session: a.Session, Mode: a.Mode, MCP: nativedirs.MountedMCP(a.Option.Agent, mcp, ad),
	})
}

func (d *Daemon) startStream(plan runtime.CommandPlan) (*runtime.Stream, error) {
	starter, ok := d.Runner.(runtime.StreamStarter)
	if !ok {
		return nil, fmt.Errorf("%s streaming requires a stream-capable runner", d.agent.Option.Agent)
	}
	plan.OwnProcessTree = true
	return starter.StartStream(plan)
}

// procExit settles the daemon after the native process died: a cancelled report when a stop
// killed mid-run work, a failed one when the process ended with a turn still open.
func (d *Daemon) procExit(proc *nativeProc, label string) {
	d.mu.Lock()
	if d.proc != proc {
		d.mu.Unlock()
		_ = proc.stream.Wait()
		close(proc.done)
		return
	}
	proc.exiting = true
	turnDone := proc.turnDone
	d.mu.Unlock()

	err := proc.stream.Wait()
	stderr := strings.TrimSpace(proc.stream.Stderr())
	d.mu.Lock()
	d.disarmTurnLocked()
	// The protocol reader signals EOF before invoking OnExit. Let the turn
	// goroutine consume its final result before reporting an unexpected exit.
	if turnDone != nil {
		d.mu.Unlock()
		<-turnDone
		d.mu.Lock()
	}
	if d.running {
		remaining := d.worktreeStateLocked()
		if d.running && d.stopping {
			d.appendReportLocked(Event{Status: "cancelled", Failure: "Native execution terminated after cancellation", Worktree: remaining})
		} else if d.running {
			failure := label + " ended before the turn settled"
			if err != nil {
				failure = label + " failed: " + runtime.RedactSecrets(err.Error())
			}
			if stderr != "" {
				failure += "; stderr: " + runtime.RedactSecrets(withoutCodexTelemetry(stderr))
			}
			d.appendReportLocked(Event{Status: "failed", Failure: failure, Worktree: remaining})
		}
	}
	d.proc, d.exec = nil, nil
	d.running = false
	if !d.timeoutCallsPendingLocked() {
		d.turn = nil
	}
	d.mu.Unlock()
	close(proc.done)
	d.deliverQueue()
}

// worktreeStateLocked releases d.mu for the git snapshot and reacquires it
// before returning. Callers keep the turn running while collecting it.
func (d *Daemon) worktreeStateLocked() string {
	if d.agent.Worktree == nil {
		return ""
	}
	worktree := *d.agent.Worktree
	d.mu.Unlock()
	remaining := worktreeRemaining(d.Runner, &worktree)
	d.mu.Lock()
	return remaining
}
