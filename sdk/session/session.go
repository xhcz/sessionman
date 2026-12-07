// Package session exposes SessionMan's persistent native session lifecycle
// (aligned with the `sm session` command namespace), supporting multi-turn
// reuse, live mid-turn Steer, Cancel, Close, and real-time OnUsage/OnSession
// callbacks over SessionMan's single headless execution contract.
package session

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/execution"
	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/sdk"
)

// Handle wraps a persistent native headless agent process over SessionMan's
// single execution contract.
type Handle struct {
	agent     string
	stream    *runtime.Stream
	sess      headless.Session
	closeOnce sync.Once
}

// Open launches or resumes the agent over its native headless transport
// (ACP for agy, stream-json for claude, app-server for codex, rpc for pi) and
// returns a persistent Handle. Callers must call Close when finished.
func Open(req sdk.TurnRequest) (*Handle, error) {
	if strings.TrimSpace(req.Agent) == "" {
		return nil, fmt.Errorf("agent is required")
	}
	transport, ok := agentparams.HeadlessTransport(req.Agent)
	if !ok {
		return nil, fmt.Errorf("unsupported agent %q", req.Agent)
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = "."
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("resolve cwd: %w", err)
	}

	mapped, err := agentparams.Build(req.Agent, transport, agentparams.Request{
		Cwd:          absCwd,
		Model:        req.Model,
		Effort:       req.Effort,
		Mode:         req.Mode,
		Session:      req.Session,
		SystemPrompt: req.SystemPrompt,
		UserConfig:   req.UserConfig,
		Minimum:      req.Minimum,
		Flags:        req.Flags,
	})
	if err != nil {
		return nil, err
	}

	plan := runtime.CommandPlan{
		Executable: mapped.Executable,
		Args:       mapped.Args,
		Cwd:        absCwd,
		Agent:      req.Agent,
	}
	if req.Agent == "agy" {
		plan.UnsetEnv = []string{hooks.SessionReportEnv}
		plan.Env = map[string]string{"SM_MCP_CWD": absCwd}
	}
	if err := runtime.ApplyDirs(&plan, req.SessionDir, req.ConfigDir); err != nil {
		return nil, err
	}

	stream, err := (runtime.ExecRunner{}).StartStream(plan)
	if err != nil {
		return nil, fmt.Errorf("%s execution failed: %s", req.Agent, runtime.RedactSecrets(err.Error()))
	}

	sess, err := execution.Open(req.Agent, stream, mapped, headless.Handlers{
		OnLine:    req.OnLine,
		OnSession: req.OnSession,
		OnUsage:   req.OnUsage,
	})
	if err != nil {
		shutdownStream(stream)
		return nil, err
	}
	return &Handle{
		agent:  req.Agent,
		stream: stream,
		sess:   sess,
	}, nil
}

func (h *Handle) wrapErr(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return err
	}
	msg := fmt.Sprintf("%s execution failed: %s", h.agent, runtime.RedactSecrets(err.Error()))
	if h.stream != nil {
		if stderr := runtime.RedactSecrets(strings.TrimSpace(h.stream.Stderr())); stderr != "" && !strings.Contains(err.Error(), "stderr:") {
			msg += "; stderr: " + stderr
		}
	}
	return fmt.Errorf("%s", msg)
}

// Start opens or resumes the native session.
func (h *Handle) Start(ctx context.Context) (string, error) {
	id, err := h.sess.Start(ctx)
	if err != nil {
		return "", h.wrapErr(ctx, err)
	}
	return id, nil
}

// Turn executes one prompt on the persistent session, blocking until settled.
// onReady runs once the prompt is accepted, after which Steer and Cancel may be used.
func (h *Handle) Turn(ctx context.Context, prompt string, onReady func()) (sdk.TurnResult, error) {
	res, err := h.sess.Turn(ctx, prompt, onReady)
	if err != nil {
		return sdk.TurnResult{}, h.wrapErr(ctx, err)
	}
	return sdk.TurnResult{
		SessionID: res.SessionID,
		Completed: res.Completed,
		Cancelled: res.Cancelled,
		Failure:   res.Failure,
		Text:      res.Text,
		Usage:     res.Usage,
	}, nil
}

// Steer sends a live mid-turn steer message to the running turn, returning
// sdk.Steered when delivered to an active turn or sdk.Idle when no turn is running.
func (h *Handle) Steer(ctx context.Context, message string) (string, error) {
	return h.sess.Steer(ctx, message)
}

// Cancel requests cancellation of the active turn.
func (h *Handle) Cancel() error {
	return h.sess.Cancel()
}

// PID returns the underlying OS process ID of the native agent, or 0 if unavailable.
func (h *Handle) PID() int {
	if h == nil || h.stream == nil {
		return 0
	}
	return h.stream.PID()
}

// Close shuts down the underlying native agent process.
func (h *Handle) Close() error {
	h.closeOnce.Do(func() {
		shutdownStream(h.stream)
	})
	return nil
}

func shutdownStream(stream *runtime.Stream) {
	if stream == nil {
		return
	}
	_ = stream.CloseStdin()
	done := make(chan struct{})
	go func() {
		_ = stream.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		stream.Kill()
		<-done
	}
}
