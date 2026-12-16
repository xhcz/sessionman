package subagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/execution"
	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
)

// steerPrefix frames mid-turn text so the model attributes it to its coordinator instead of
// treating it as injection inside command output (verified hazard: unframed steers are ignored).
const steerPrefix = "Message from your coordinator (via sessionman Send):\n"

// headlessState is the per-process scratch beside the live headless session.
type headlessState struct {
	session      headless.Session
	stderrOffset int
	// piOffset is the Pi session file size at round start; the observer's provider-request
	// records after it are this round's effort evidence.
	piOffset int64
	// sawUsage records whether OnUsage updated contextTokens during the current turn,
	// so finishHeadlessTurn only falls back to TurnResult.Usage when no live usage arrived.
	sawUsage bool
}

func (d *Daemon) sendHeadlessLocked(message queuedMessage, delivery string) controlResponse {
	seq := LastEventSeq(d.Dir)
	if d.running && (delivery == "queued" || !d.turn.ready || d.turn.settled.Load()) {
		d.queue = append(d.queue, message)
		return controlResponse{Disposition: "queued", Seq: seq}
	}
	if message.timeoutSeconds != nil && *message.timeoutSeconds != d.agent.TimeoutSeconds {
		meta := d.meta
		meta.TimeoutSeconds = *message.timeoutSeconds
		if err := WriteMeta(d.Dir, meta); err != nil {
			return controlResponse{Error: fmt.Sprintf("save timeout_seconds: %v", err)}
		}
		d.meta.TimeoutSeconds = meta.TimeoutSeconds
		d.agent.TimeoutSeconds = meta.TimeoutSeconds
	}
	cold := d.proc == nil
	if cold {
		if err := d.startHeadlessLocked(); err != nil {
			return controlResponse{Error: err.Error()}
		}
	}
	state := d.exec
	if d.running {
		turn := d.turn
		// Release d.mu while Steer awaits the backend reply: readLoop may invoke
		// OnUsage/OnSession synchronously on the same stream before delivering the
		// steer reply, which would otherwise deadlock on d.mu.
		d.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		disposition, err := state.session.Steer(ctx, steerPrefix+message.text)
		if err == nil {
			err = ctx.Err()
		}
		cancel()
		d.mu.Lock()
		if err != nil {
			return controlResponse{Error: err.Error()}
		}
		if msg := d.timeoutSendErrorLocked(); msg != "" {
			return controlResponse{Error: msg}
		}
		if turn.timedOut {
			return controlResponse{Error: "turn reached its timeout while sending; retry shortly"}
		}
		if disposition == headless.Idle {
			if d.stopping {
				return controlResponse{Error: "daemon is stopping; no message accepted"}
			}
			if d.trimming {
				return controlResponse{Error: "ExternalSubagent is currently trimming; retry shortly"}
			}
			if d.lastStatus == "failed" || d.lastStatus == "cancelled" {
				return controlResponse{Error: fmt.Sprintf("ExternalSubagent %s cannot resume after %s; session may be incomplete; no new session created", d.agent.ID, d.lastStatus)}
			}
			if !d.running {
				// The turn settled while Steer was in flight and deliverQueue already
				// ran; start a fresh round directly so the message is not stranded.
				return d.sendAdapterLocked(message, "steer")
			}
			// A settled turn cannot consume the message; the daemon owns its next-round delivery.
			d.queue = append(d.queue, message)
			return controlResponse{Disposition: "queued", Seq: LastEventSeq(d.Dir)}
		}
		return controlResponse{Disposition: "steered", Seq: LastEventSeq(d.Dir)}
	}
	state.stderrOffset = len(d.proc.stream.Stderr())
	state.piOffset = 0
	state.sawUsage = false
	if d.agent.Option.Agent == "pi" {
		if info, err := os.Stat(d.agent.Session); err == nil {
			state.piOffset = info.Size()
		}
	}
	d.startHeadlessTurn(state, message.text, cold)
	return controlResponse{Disposition: "started", Seq: seq}
}

// Admit and arm the turn before any protocol handshake. Give fast adapters a
// brief chance to accept the prompt before returning "started" to the caller.
func (d *Daemon) startHeadlessTurn(state *headlessState, prompt string, cold bool) {
	turn := &turnTimeout{}
	ready := make(chan struct{})
	proc := d.proc
	done := make(chan struct{})
	proc.turnDone = done
	d.running = true
	d.turn = turn
	d.armTurnLocked(turn, state)
	go func() {
		var signal sync.Once
		defer func() {
			signal.Do(func() { close(ready) })
			close(done)
			d.deliverQueue()
		}()

		if cold {
			id, err := state.session.Start(context.Background())
			if err != nil {
				if !errors.Is(err, headless.ErrExited) {
					turn.settled.Store(true)
					d.finishHeadlessTurn(state, turn, headless.TurnResult{}, err)
					proc.stream.Kill()
				}
				return
			}
			d.mu.Lock()
			if d.turn == turn && !d.stopping {
				if id != "" {
					d.agent.NativeID = id
					if d.agent.Option.Agent != "pi" {
						d.agent.Session = id
					}
				}
				d.persistMetaLocked()
			}
			d.mu.Unlock()
		}
		d.mu.Lock()
		if d.turn != turn || d.stopping {
			d.mu.Unlock()
			return
		}
		if turn.timedOut {
			d.mu.Unlock()
			turn.settled.Store(true)
			d.finishHeadlessTurn(state, turn, headless.TurnResult{}, fmt.Errorf("turn deadline expired before submitting the native prompt"))
			proc.stream.Kill()
			return
		}
		turn.promptStarted = true
		d.mu.Unlock()
		res, err := state.session.Turn(context.Background(), prompt, func() {
			d.mu.Lock()
			turn.ready = true
			d.mu.Unlock()
			signal.Do(func() { close(ready) })
		})
		if !errors.Is(err, headless.ErrExited) {
			turn.settled.Store(true)
			d.finishHeadlessTurn(state, turn, res, err)
		}
	}()

	d.mu.Unlock()
	wait := time.NewTimer(time.Second)
	defer wait.Stop()
	select {
	case <-ready:
	case <-proc.done:
	case <-wait.C:
	}
	d.mu.Lock()
}

func (d *Daemon) startHeadlessLocked() error {
	a := d.agent
	agent := a.Option.Agent
	transport, ok := agentparams.HeadlessTransport(agent)
	if !ok {
		return fmt.Errorf("%s has no native subagent execution adapter", agent)
	}
	if err := d.preStartLocked(); err != nil {
		return err
	}
	if agent == "pi" {
		if err := d.preparePiSessionLocked(); err != nil {
			return err
		}
	}
	dirs := d.launchDirs()
	ad := nativedirs.Cached(agent)
	var override *nativedirs.AgentDirs
	var err error
	if agent != "agy" && dirs.ConfigDir != nativedirs.FromEnv().ConfigDir {
		override, err = nativedirs.Resolve(agent, dirs)
		if err != nil {
			return err
		}
		ad = override
	}
	req, err := d.parameterRequest(ad)
	if err != nil {
		return err
	}
	if agent == "agy" {
		override, err = nativedirs.ResolveAgyLaunch(dirs, req, transport)
		if err != nil {
			return err
		}
		req.MCP = override.MCP
	}
	mapped, err := agentparams.Build(agent, transport, req)
	if err != nil {
		return err
	}
	plan, auth, err := d.launchPlan(req, mapped, override, dirs.ConfigDir)
	if err != nil {
		return err
	}
	stream, err := d.startStream(plan)
	if err != nil {
		return err
	}
	proc := &nativeProc{stream: stream, done: make(chan struct{})}
	state := &headlessState{}
	session, err := execution.Open(agent, stream, mapped, headless.Handlers{
		OnSession: d.handleSession,
		OnUsage:   d.handleUsage,
		OnExit:    func() { d.procExit(proc, agent+" execution") },
		OnDebug:   d.debugf,
	})
	if err != nil {
		stream.Kill()
		_ = stream.Wait()
		return err
	}
	state.session = session
	d.proc, d.exec, d.procAuth = proc, state, auth

	return nil
}

func (d *Daemon) launchDirs() nativedirs.Dirs {
	dirs := nativedirs.FromEnv()
	if dirs.ConfigDir == "" && d.agent.Option.EffectiveUnifiedConfig() && d.Home != "" {
		dirs.ConfigDir = filepath.Join(d.Home, ".sessionman", "config")
	}
	return dirs
}

// launchPlan adds the per-agent process environment around the protocol plan.
func (d *Daemon) launchPlan(req agentparams.Request, mapped agentparams.Plan, ad *nativedirs.AgentDirs, configDir string) (runtime.CommandPlan, Auth, error) {
	agent := d.agent.Option.Agent
	plan := runtime.CommandPlan{Executable: mapped.Executable, Args: mapped.Args, ClaudeMCP: mapped.ClaudeMCP, Cwd: req.Cwd, Env: map[string]string{}, UnsetEnv: []string{hooks.SessionReportEnv, ExternalEventsEnv}, Agent: agent}
	// The native agent can host nested MCP servers. Their owner is this
	// daemon, even if its own owner is renewable.
	if d.meta.OwnerLease != "" {
		plan.UnsetEnv = append(plan.UnsetEnv, "SM_SUBAGENT_OWNER_LEASE", "SM_SUBAGENT_OWNER_LEASE_TTL")
		plan.Env["SM_SUBAGENT_OWNER_ID"] = "subagent-" + d.meta.ID
		plan.Env["SM_SUBAGENT_OWNER_PID"] = fmt.Sprint(os.Getpid())
	}
	var auth Auth
	for key, value := range mapped.Env {
		plan.Env[key] = value
	}
	if ad != nil {
		plan.NativeDirs = ad
		for k, v := range nativedirs.MergeEnv(ad) {
			plan.Env[k] = v
		}
		plan.Env["SM_CONFIG_DIR"] = configDir
	}
	switch agent {
	case "agy":
		for k, v := range d.agyEnvironment() {
			plan.Env[k] = v
		}
	case "codex":
		plan.Env["RUST_LOG"] = codexTelemetryFilter
		// Codex colors its log lines even into a pipe, which breaks the telemetry parser.
		plan.Env["NO_COLOR"] = "1"
		codexHome := plan.Env["CODEX_HOME"]
		if codexHome == "" {
			codexHome = os.Getenv("CODEX_HOME")
		}
		auth = Auth{Key: "CODEX_HOME", Dir: codexHome}
	case "pi":
		if d.agent.Option.Effort != "" {
			observerArgs, observerEnv, err := preparePiObserver(d.agent)
			if err != nil {
				return plan, auth, err
			}
			plan.Args = append(plan.Args, observerArgs...)
			for key, value := range observerEnv {
				plan.Env[key] = value
			}
		}
		piDir := plan.Env["PI_CODING_AGENT_DIR"]
		if piDir == "" {
			piDir = os.Getenv("PI_CODING_AGENT_DIR")
		}
		auth = Auth{Key: "PI_CODING_AGENT_DIR", Dir: piDir}
	}
	return plan, auth, nil
}

func (d *Daemon) preparePiSessionLocked() error {
	a := d.agent
	if a.Session == "" {
		dir := filepath.Join(d.Home, ".local", "state", "sessionman", "subagents", a.ID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		a.Session = filepath.Join(dir, "session.jsonl")
	} else if _, err := os.Stat(a.Session); err != nil {
		return fmt.Errorf("original Pi session unavailable: %w; no replacement created", err)
	}
	return nil
}

func (d *Daemon) agyEnvironment() map[string]string {
	env := map[string]string{"SM_MCP_CWD": d.agent.Cwd, "SM_HOST_AGENT_DIR": d.Dir, "SM_DELEGATION_DEPTH": fmt.Sprint(d.meta.DelegationDepth + 1)}
	if home := os.Getenv("SM_SUBAGENT_HOME"); home != "" {
		env["SM_SUBAGENT_HOME"] = home
	}
	return env
}

// handleSession records the native session an agent reports when it only assigns one during
// a turn, and refuses a different one on a resumed session.
func (d *Daemon) handleSession(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return
	}
	a := d.agent
	switch {
	case a.NativeID == "":
		a.NativeID = id
		if a.Option.Agent != "pi" {
			a.Session = id
		}
		d.persistMetaLocked()
	case a.NativeID != id:
		d.stopping = true
		d.disarmTurnLocked()
		d.running = false
		d.appendReportLocked(Event{Status: "failed", Failure: fmt.Sprintf("%s returned a different native session; no replacement accepted", a.Option.Agent)})
		if d.proc != nil {
			d.proc.stream.Kill()
		}
	}
}

// handleUsage tracks live per-step context usage and notifies the parent when
// usage reaches a new 120%, 300%, or 1000% milestone of optimal_context_tokens.
func (d *Daemon) handleUsage(raw json.RawMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping || d.trimming {
		return
	}
	if d.recordUsageLocked(raw) && d.exec != nil {
		d.exec.sawUsage = true
	}
}

func (d *Daemon) recordUsageLocked(raw json.RawMessage) bool {
	tokens, ok := ExtractContextTokens(d.agent.Option.Agent, raw)
	if !ok {
		return false
	}
	d.contextTokens = tokens
	threshold := d.agent.Option.EffectiveOptimalContextTokens()
	step, milestonePct := ContextNotifyStep(tokens, threshold)
	if step > d.contextNotifiedStep {
		d.contextNotifiedStep = step
		d.persistMetaLocked()
		pct := ContextUsagePercent(tokens, threshold)
		target := d.agent.ID
		if d.agent.Name != "" {
			target = fmt.Sprintf("%s (name=%s)", d.agent.ID, d.agent.Name)
		}
		msg := fmt.Sprintf("ExternalSubagent %s context reached %d tokens (%d%% of %d optimal working tokens; %d%% milestone). Consider calling TrimExternalSubagent({\"task_id\": %q}) once idle.",
			target, tokens, pct, threshold, milestonePct, d.agent.ID)
		if _, err := AppendEvent(d.Dir, Event{
			Kind:                 "message",
			Source:               "system",
			Message:              msg,
			ContextTokens:        tokens,
			OptimalContextTokens: threshold,
		}); err != nil {
			d.debugf("append context notice failed: %v", err)
		}
	}
	return true
}

func (d *Daemon) finishHeadlessTurn(state *headlessState, turn *turnTimeout, res headless.TurnResult, turnErr error) {
	d.mu.Lock()
	if d.turn != turn || !d.running || d.stopping {
		d.mu.Unlock()
		return
	}
	d.disarmTurnLocked()
	remaining := d.worktreeStateLocked()
	if !d.running {
		d.mu.Unlock()
		return
	}
	if !state.sawUsage && len(res.Usage) > 0 {
		d.recordUsageLocked(res.Usage)
	}
	agent := d.agent.Option.Agent
	report := Event{
		Status:               "completed",
		Report:               res.Text,
		Usage:                res.Usage,
		Worktree:             remaining,
		ContextTokens:        d.contextTokens,
		OptimalContextTokens: d.agent.Option.EffectiveOptimalContextTokens(),
	}
	failure := res.Failure
	switch agent {
	case "agy":
		report.Auth = "agy native credential resolution (no identity override)"
		if d.agent.Option.Effort != "" {
			report.Evidence = "WARNING: agy accepted the thought_level request=" + d.agent.Option.Effort + "; native provider request effort was not recorded and is unverified"
		}
	case "codex":
		stderr := d.proc.stream.Stderr()
		if state.stderrOffset <= len(stderr) {
			stderr = stderr[state.stderrOffset:]
		}
		report.Evidence, _ = verifyCodex(d.agent, stderr)
	case "pi":
		if d.agent.Option.Effort != "" && failure == "" && turnErr == nil && res.Completed {
			var err error
			report.Evidence, err = verifyPi(d.agent, state.piOffset)
			if err != nil {
				failure = err.Error()
			}
		}
	}
	switch {
	case turnErr != nil:
		report.Status, report.Report = "failed", ""
		report.Failure = "ExternalSubagent failed: " + runtime.RedactSecrets(turnErr.Error())
	case failure != "":
		report.Status = "failed"
		report.Failure = "ExternalSubagent failed: " + runtime.RedactSecrets(failure)
	case turn.cancelRequested && res.Cancelled && !res.Completed:
		turn.discarded += len(d.queue)
		d.queue = nil
		report.Status = "timed_out"
		report.Failure = "ExternalSubagent reached its turn timeout and was cancelled gracefully. Its native session is idle and can continue with SendExternalSubagentMessage."
		if turn.discarded > 0 {
			report.Failure += fmt.Sprintf(" Discarded %d queued message(s).", turn.discarded)
		}
	case res.Cancelled && !res.Completed:
		report.Status, report.Report, report.Failure = "cancelled", "", "Native turn cancelled"
	case !res.Completed || strings.TrimSpace(res.Text) == "":
		report.Status, report.Report = "failed", ""
		report.Failure = "ExternalSubagent exited without a complete report; no implicit retry"
	}
	d.running = false
	if !d.timeoutCallsPendingLocked() {
		d.turn = nil
	}
	d.appendReportLocked(report)
	d.mu.Unlock()
}
