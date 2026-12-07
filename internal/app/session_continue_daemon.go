package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/codexrpc"
	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/hooks"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
	transcript "github.com/xhcz/sessionman/protocol/transcript"
)

const (
	defaultContinueKeepAlive = 15 * time.Minute
	continueKeepAliveEnv     = "SM_CONTINUE_KEEP_ALIVE"
	continueDaemonDirEnv     = "SM_CONTINUE_DAEMON_DIR"
	maxContinueDaemonsOwner  = 4
)

// parseContinueKeepAlive parses the opt-in keep-alive TTL from CLI flag or
// SM_CONTINUE_KEEP_ALIVE. Disabled (0) by default for strict backward compatibility.
func parseContinueKeepAlive(flagSet bool, flagVal string) (time.Duration, error) {
	raw := ""
	source := ""
	if flagSet {
		raw = strings.TrimSpace(flagVal)
		source = "--keep-alive"
	} else if envVal := strings.TrimSpace(os.Getenv(continueKeepAliveEnv)); envVal != "" {
		raw = envVal
		source = continueKeepAliveEnv
	}
	if raw == "" {
		return 0, nil
	}
	switch strings.ToLower(raw) {
	case "0", "false", "off", "no":
		return 0, nil
	case "1", "true", "on", "yes":
		return defaultContinueKeepAlive, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s duration %q: %w", source, raw, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("%s must be non-negative, got %q", source, raw)
	}
	return d, nil
}

type continueDaemonRequest struct {
	Op        string                   `json:"op"` // "turn" or "stop"
	Agent     string                   `json:"agent,omitempty"`
	Request   runtime.RunRequest       `json:"request,omitempty"`
	Workspace string                   `json:"workspace,omitempty"`
	Session   sessions.ProtocolSession `json:"session,omitempty"`
	Stream    bool                     `json:"stream,omitempty"`
	Duplex    bool                     `json:"duplex,omitempty"`
	Output    OutputFormat             `json:"output,omitempty"`
}

type continueDaemonFrame struct {
	Kind  string          `json:"kind"` // "event", "output", "done", "error", "busy"
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

type continueDaemonMeta struct {
	OwnerPID int    `json:"ownerPid"`
	PID      int    `json:"pid"`
	Socket   string `json:"socket"`
	LastUsed int64  `json:"lastUsedUnixNano"`
}

// continueDaemonSocketDir returns a short, per-user 0700 directory so Unix
// domain socket paths stay well below macOS's 104-byte sun_path limit.
func continueDaemonSocketDir() (string, error) {
	dir := strings.TrimSpace(os.Getenv(continueDaemonDirEnv))
	if dir == "" {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("sm-cd-%d", os.Getuid()))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func fileDigest(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func generatedCodexHooksPath() string {
	ad := nativedirs.Cached("codex")
	if ad == nil || !slices.Contains(ad.Generated, "hooks.json") {
		return ""
	}
	return filepath.Join(ad.GenHome, "hooks.json")
}

// continueDaemonScopeHash isolates resident workers by agent, workspace,
// process environment, binary identity, Codex config/hooks, and owner PID.
func continueDaemonScopeHash(agentID, workspace string, request runtime.RunRequest, ownerPID int) string {
	h := sha256.New()
	write := func(k, v string) {
		_, _ = io.WriteString(h, k)
		_, _ = io.WriteString(h, "=")
		_, _ = io.WriteString(h, v)
		_, _ = io.WriteString(h, "\x00")
	}
	write("agent", agentID)
	write("workspace", workspace)
	write("ownerPid", strconv.Itoa(ownerPID))
	if exe, err := os.Executable(); err == nil {
		write("exe", exe)
		if info, err := os.Stat(exe); err == nil {
			write("exeStat", fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano()))
		}
	}
	codexHome := nativedirs.CodexHome()
	write("codexHome", codexHome)
	write("configDigest", fileDigest(filepath.Join(codexHome, "config.toml")))
	write("hooksDigest", fileDigest(filepath.Join(codexHome, "hooks.json")))
	write("genHooks", generatedCodexHooksPath())

	// Include process-level codex app-server flags & options.
	write("mode", request.Mode)
	if request.UserConfig != nil {
		write("userConfig", strconv.FormatBool(*request.UserConfig))
	}
	write("minimum", strconv.FormatBool(request.Minimum))
	if mcpRaw, err := json.Marshal(request.MCP); err == nil {
		write("mcp", string(mcpRaw))
	}
	write("flags", strings.Join(request.Flags, "\x1f"))

	// Full sorted environment guarantees per-robot and per-chat isolation
	// (KERNEL_URL, KERNEL_AGENT_TOKEN, CAVE_CURRENT_CHAT, CAVE_AUTHORIZED_ROOTS, etc.).
	env := os.Environ()
	sort.Strings(env)
	for _, kv := range env {
		if strings.HasPrefix(kv, continueKeepAliveEnv+"=") {
			continue
		}
		write("env", kv)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func continueThreadSpecKey(workspace string, req runtime.RunRequest) string {
	raw, _ := json.Marshal(struct {
		Workspace    string
		Model        string
		Effort       string
		SystemPrompt string
		Mode         string
		Minimum      bool
		MCP          agentparams.MCPConfig
		Flags        []string
	}{
		Workspace:    workspace,
		Model:        req.Model,
		Effort:       req.Effort,
		SystemPrompt: req.SystemPrompt,
		Mode:         req.Mode,
		Minimum:      req.Minimum,
		MCP:          req.MCP,
		Flags:        req.Flags,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// fingerprintProtocolMessage hashes the model-visible semantics of a single
// ProtocolMessage (ignoring volatile IDs, parent links, and timestamps).
func fingerprintProtocolMessage(m sessions.ProtocolMessage) string {
	raw, _ := json.Marshal(struct {
		Source     string                    `json:"s"`
		Mutability string                    `json:"m"`
		Slot       string                    `json:"sl,omitempty"`
		Content    []transcript.ContentBlock `json:"c,omitempty"`
		ToolResult *transcript.ToolResult    `json:"tr,omitempty"`
	}{
		Source:     m.Source,
		Mutability: m.Mutability,
		Slot:       m.Slot,
		Content:    m.Content,
		ToolResult: m.ToolResult,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func fingerprintProtocolMessages(msgs []sessions.ProtocolMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = fingerprintProtocolMessage(m)
	}
	return out
}

// sessionContinueViaDaemon routes an opt-in `--keep-alive` codex continue call
// through a lazy-started, idle-TTL-reaped per-scope resident worker. Returns
// handled=false if the daemon cannot be reached or is busy, allowing seamless
// fallback to the standard one-shot execution path.
func (a App) sessionContinueViaDaemon(
	ctx context.Context,
	agentID string,
	request runtime.RunRequest,
	workspace string,
	detail sessions.ProtocolSession,
	stream, duplex bool,
	duplexReader *bufio.Reader,
	idleTTL time.Duration,
) (bool, error) {
	if agentID != "codex" || idleTTL <= 0 {
		return false, nil
	}
	sockDir, err := continueDaemonSocketDir()
	if err != nil {
		return false, nil
	}
	ownerPID := os.Getppid()
	scope := continueDaemonScopeHash(agentID, workspace, request, ownerPID)
	sockPath := filepath.Join(sockDir, scope[:16]+".sock")

	conn, err := dialOrSpawnContinueDaemon(ctx, sockDir, sockPath, idleTTL, ownerPID)
	if err != nil {
		return false, nil
	}
	defer conn.Close()

	// Cancel in-flight turn in daemon if CLI context is cancelled (SIGTERM/SIGINT).
	stopClose := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopClose:
		}
	}()
	defer close(stopClose)

	req := continueDaemonRequest{
		Op:        "turn",
		Agent:     agentID,
		Request:   request,
		Workspace: workspace,
		Session:   detail,
		Stream:    stream,
		Duplex:    duplex,
		Output:    a.structuredDefault(),
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return false, nil
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return false, nil
	}

	// Forward duplex control frames (steer/cancel) from CLI stdin to daemon.
	if duplex && duplexReader != nil {
		go func() {
			for {
				line, readErr := duplexReader.ReadBytes('\n')
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					if _, wErr := conn.Write(append(trimmed, '\n')); wErr != nil {
						return
					}
				}
				if readErr != nil {
					// Stdin EOF must NOT close the socket or cancel the running turn.
					return
				}
			}
		}()
	}

	reader := bufio.NewReaderSize(conn, 64*1024)
	started := false
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if ctx.Err() != nil {
				return true, fmt.Errorf("session continue cancelled: %w", ctx.Err())
			}
			if !started {
				// Daemon died before sending anything; fall back to one-shot cleanly.
				return false, nil
			}
			return true, fmt.Errorf("continue daemon connection closed unexpectedly: %w", err)
		}
		var frame continueDaemonFrame
		if err := json.Unmarshal(bytes.TrimSpace(line), &frame); err != nil {
			if !started {
				return false, nil
			}
			return true, fmt.Errorf("invalid continue daemon frame: %w", err)
		}
		switch frame.Kind {
		case "busy":
			// Another turn is already running on this daemon; fall back to direct run.
			return false, nil
		case "event":
			started = true
			if len(frame.Data) > 0 {
				if _, wErr := a.Stdout.Write(append(frame.Data, '\n')); wErr != nil {
					return true, wErr
				}
			}
		case "output":
			started = true
			var rawOut string
			if err := json.Unmarshal(frame.Data, &rawOut); err != nil {
				return true, err
			}
			if _, wErr := io.WriteString(a.Stdout, rawOut); wErr != nil {
				return true, wErr
			}
		case "done":
			return true, nil
		case "error":
			if !started && strings.HasPrefix(frame.Error, "daemon_unavailable:") {
				return false, nil
			}
			return true, errors.New(frame.Error)
		}
	}
}

func dialOrSpawnContinueDaemon(ctx context.Context, sockDir, sockPath string, idleTTL time.Duration, ownerPID int) (net.Conn, error) {
	dial := func() (net.Conn, error) {
		var d net.Dialer
		d.Timeout = 1 * time.Second
		return d.DialContext(ctx, "unix", sockPath)
	}
	if conn, err := dial(); err == nil {
		return conn, nil
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return nil, fmt.Errorf("resolve executable: %w", err)
	}
	evictOldOwnerDaemons(sockDir, sockPath, ownerPID, maxContinueDaemonsOwner-1)

	logPath := strings.TrimSuffix(sockPath, ".sock") + ".log"
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "session", "__continue-daemon",
		"--socket", sockPath,
		"--idle-ttl", idleTTL.String(),
		"--owner-pid", strconv.Itoa(ownerPID),
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	runtime.Detach(cmd)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, err
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if conn, err := dial(); err == nil {
			return conn, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil, fmt.Errorf("timed out waiting for continue daemon at %s", sockPath)
}

func evictOldOwnerDaemons(sockDir, keepSock string, ownerPID, maxKeep int) {
	if ownerPID <= 0 || maxKeep < 0 {
		return
	}
	entries, err := os.ReadDir(sockDir)
	if err != nil {
		return
	}
	var metas []continueDaemonMeta
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".meta") {
			continue
		}
		metaPath := filepath.Join(sockDir, e.Name())
		data, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var m continueDaemonMeta
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.Socket == keepSock {
			continue
		}
		if m.PID > 0 && !runtime.PidAlive(m.PID) {
			_ = os.Remove(metaPath)
			_ = os.Remove(m.Socket)
			continue
		}
		if m.OwnerPID == ownerPID {
			metas = append(metas, m)
		}
	}
	if len(metas) <= maxKeep {
		return
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].LastUsed < metas[j].LastUsed })
	for _, m := range metas[:len(metas)-maxKeep] {
		sendContinueDaemonStop(m.Socket)
	}
}

func sendContinueDaemonStop(sockPath string) {
	conn, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	raw, _ := json.Marshal(continueDaemonRequest{Op: "stop"})
	_, _ = conn.Write(append(raw, '\n'))
}

// sessionContinueDaemon is the hidden entry point `sm session __continue-daemon`.
func (a App) sessionContinueDaemon(ctx context.Context, args []string) error {
	var sockPath string
	idleTTL := defaultContinueKeepAlive
	ownerPID := 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--socket":
			if i+1 >= len(args) {
				return fmt.Errorf("--socket requires a value")
			}
			i++
			sockPath = args[i]
		case "--idle-ttl":
			if i+1 >= len(args) {
				return fmt.Errorf("--idle-ttl requires a value")
			}
			i++
			d, err := time.ParseDuration(args[i])
			if err != nil || d <= 0 {
				return fmt.Errorf("invalid --idle-ttl %q", args[i])
			}
			idleTTL = d
		case "--owner-pid":
			if i+1 >= len(args) {
				return fmt.Errorf("--owner-pid requires a value")
			}
			i++
			pid, err := strconv.Atoi(args[i])
			if err != nil {
				return fmt.Errorf("invalid --owner-pid %q", args[i])
			}
			ownerPID = pid
		default:
			return fmt.Errorf("unknown __continue-daemon option %q", args[i])
		}
	}
	if sockPath == "" {
		return fmt.Errorf("usage: sm session __continue-daemon --socket <path> [--idle-ttl <dur>] [--owner-pid <pid>]")
	}
	d := newContinueDaemon(a, sockPath, idleTTL, ownerPID)
	return d.Run(ctx)
}

type continueDaemon struct {
	app      App
	sockPath string
	metaPath string
	idleTTL  time.Duration
	ownerPID int

	mu        sync.Mutex
	busy      bool
	stopping  bool
	idleTimer *time.Timer
	quit      chan struct{}
	quitOnce  sync.Once

	// Persistent codex app-server state (lazily started on first turn).
	stream            *runtime.Stream
	client            *codexrpc.Client
	activeThreadID    string
	activeRolloutPath string
	activeSpecKey     string
	activeHistoryKeys []string
	activeTurnSeq     int

	// Background pre-warmed standby thread for zero-cold-start prefix misses.
	standbyMu       sync.Mutex
	standbyThreadID string
	standbySpecKey  string
	standbyWarming  bool

	// Optional test hooks / counters.
	statsMu sync.Mutex
	stats   continueDaemonStats
}

type continueDaemonStats struct {
	Spawns        int
	WarmHits      int
	InjectAppends int
	StandbyHits   int
	ColdResumes   int
}

func newContinueDaemon(a App, sockPath string, idleTTL time.Duration, ownerPID int) *continueDaemon {
	if idleTTL <= 0 {
		idleTTL = defaultContinueKeepAlive
	}
	return &continueDaemon{
		app:      a,
		sockPath: sockPath,
		metaPath: strings.TrimSuffix(sockPath, ".sock") + ".meta",
		idleTTL:  idleTTL,
		ownerPID: ownerPID,
		quit:     make(chan struct{}),
	}
}

func (d *continueDaemon) shutdown() {
	d.quitOnce.Do(func() { close(d.quit) })
}

func (d *continueDaemon) writeMeta() {
	meta := continueDaemonMeta{
		OwnerPID: d.ownerPID,
		PID:      os.Getpid(),
		Socket:   d.sockPath,
		LastUsed: time.Now().UnixNano(),
	}
	data, _ := json.Marshal(meta)
	tmp := d.metaPath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, d.metaPath)
	}
}

func (d *continueDaemon) resetIdleTimerLocked() {
	if d.idleTimer != nil {
		d.idleTimer.Stop()
	}
	d.idleTimer = time.AfterFunc(d.idleTTL, func() {
		d.mu.Lock()
		busy := d.busy
		if !busy {
			d.stopping = true
		}
		d.mu.Unlock()
		if !busy {
			d.shutdown()
		}
	})
}

func (d *continueDaemon) watchOwner() {
	if d.ownerPID <= 0 {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.quit:
			return
		case <-ticker.C:
			if !runtime.PidAlive(d.ownerPID) {
				d.mu.Lock()
				d.stopping = true
				d.mu.Unlock()
				d.shutdown()
				return
			}
		}
	}
}

func (d *continueDaemon) Run(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(d.sockPath), 0o700); err != nil {
		return err
	}
	// If another live daemon already owns this socket, exit cleanly.
	if existing, err := net.DialTimeout("unix", d.sockPath, 200*time.Millisecond); err == nil {
		existing.Close()
		return nil
	}
	_ = os.Remove(d.sockPath)
	listener, err := net.Listen("unix", d.sockPath)
	if err != nil {
		return fmt.Errorf("listen continue daemon socket %s: %w", d.sockPath, err)
	}
	_ = os.Chmod(d.sockPath, 0o600)
	d.writeMeta()

	d.mu.Lock()
	d.resetIdleTimerLocked()
	d.mu.Unlock()

	go d.watchOwner()
	go func() {
		select {
		case <-ctx.Done():
			d.shutdown()
		case <-d.quit:
		}
	}()
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go d.serveConn(conn)
		}
	}()

	<-d.quit
	_ = listener.Close()
	d.closeClient()
	_ = os.Remove(d.sockPath)
	_ = os.Remove(d.metaPath)
	return nil
}

func (d *continueDaemon) closeClient() {
	d.mu.Lock()
	s := d.stream
	d.stream = nil
	d.client = nil
	d.activeThreadID = ""
	d.activeRolloutPath = ""
	d.activeSpecKey = ""
	d.activeHistoryKeys = nil
	d.activeTurnSeq = 0
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	d.mu.Unlock()

	d.standbyMu.Lock()
	d.standbyThreadID = ""
	d.standbySpecKey = ""
	d.standbyMu.Unlock()

	if s != nil {
		shutdownStream(s)
	}
}

func (d *continueDaemon) serveConn(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	var req continueDaemonRequest
	if err := json.Unmarshal(bytes.TrimSpace(line), &req); err != nil {
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "error", Error: fmt.Sprintf("invalid request: %v", err)})
		return
	}
	if req.Op == "stop" {
		d.mu.Lock()
		busy := d.busy
		if !busy {
			d.stopping = true
		}
		d.mu.Unlock()
		if !busy {
			_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "done"})
			d.shutdown()
		} else {
			_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "busy"})
		}
		return
	}
	if req.Op != "turn" {
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "error", Error: fmt.Sprintf("unknown op %q", req.Op)})
		return
	}

	d.mu.Lock()
	if d.stopping {
		d.mu.Unlock()
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "error", Error: "daemon_unavailable: stopping"})
		return
	}
	if d.busy {
		d.mu.Unlock()
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "busy"})
		return
	}
	d.busy = true
	if d.idleTimer != nil {
		d.idleTimer.Stop()
	}
	d.mu.Unlock()

	var releaseOnce sync.Once
	releaseBusy := func() {
		releaseOnce.Do(func() {
			d.mu.Lock()
			d.busy = false
			if !d.stopping {
				d.resetIdleTimerLocked()
			}
			d.mu.Unlock()
			d.writeMeta()
		})
	}
	defer releaseBusy()

	d.handleTurn(conn, reader, req, releaseBusy)
}

func writeDaemonFrame(w io.Writer, frame continueDaemonFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}

// daemonFrameWriter bridges continueStreamWriter's NDJSON writes onto the Unix
// socket as `{kind:"event", data:<line>}` frames.
type daemonFrameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *daemonFrameWriter) Write(p []byte) (int, error) {
	trimmed := bytes.TrimSpace(p)
	if len(trimmed) == 0 {
		return len(p), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := writeDaemonFrame(w.w, continueDaemonFrame{Kind: "event", Data: append(json.RawMessage(nil), trimmed...)}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (d *continueDaemon) ensureCodexClient(ctx context.Context, mapped agentparams.Plan, cwd string) (*codexrpc.Client, *runtime.Stream, error) {
	if d.client != nil && d.client.Alive() {
		return d.client, d.stream, nil
	}
	if d.stream != nil {
		shutdownStream(d.stream)
		d.stream = nil
		d.client = nil
		d.invalidateActive()
	}
	starter, ok := d.app.Runner.(runtime.StreamStarter)
	if !ok {
		return nil, nil, fmt.Errorf("codex continue requires a stream runner")
	}
	plan := runtime.CommandPlan{
		Executable: mapped.Executable,
		Args:       mapped.Args,
		Cwd:        cwd,
		UnsetEnv:   []string{hooks.SessionReportEnv},
		Agent:      "codex",
	}
	stream, err := starter.StartStream(plan)
	if err != nil {
		return nil, nil, fmt.Errorf("codex execution failed: %s", runtime.RedactSecrets(err.Error()))
	}
	client := codexrpc.New(stream, codexrpc.Options{
		Params:    mapped.Params,
		HooksFile: generatedCodexHooksPath(),
		KeepAlive: true,
	}, headless.Handlers{})
	if err := client.Initialize(ctx); err != nil {
		shutdownStream(stream)
		return nil, nil, fmt.Errorf("codex execution failed: %s", runtime.RedactSecrets(err.Error()))
	}
	d.stream = stream
	d.client = client
	d.statsMu.Lock()
	d.stats.Spawns++
	d.statsMu.Unlock()
	return client, stream, nil
}

func (d *continueDaemon) invalidateActive() {
	d.activeThreadID = ""
	d.activeRolloutPath = ""
	d.activeSpecKey = ""
	d.activeHistoryKeys = nil
	d.activeTurnSeq = 0
}

func (d *continueDaemon) claimStandby(specKey string) string {
	d.standbyMu.Lock()
	defer d.standbyMu.Unlock()
	if d.standbyThreadID != "" && d.standbySpecKey == specKey {
		id := d.standbyThreadID
		d.standbyThreadID = ""
		d.standbySpecKey = ""
		return id
	}
	return ""
}

func (d *continueDaemon) warmStandbyAsync(client *codexrpc.Client, specKey string, params map[string]any) {
	if client == nil || !client.Alive() {
		return
	}
	d.standbyMu.Lock()
	if d.standbyWarming || (d.standbyThreadID != "" && d.standbySpecKey == specKey) {
		d.standbyMu.Unlock()
		return
	}
	d.standbyWarming = true
	d.standbyMu.Unlock()

	paramsCopy := make(map[string]any, len(params))
	for k, v := range params {
		paramsCopy[k] = v
	}
	go func() {
		defer func() {
			d.standbyMu.Lock()
			d.standbyWarming = false
			d.standbyMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if !client.Alive() {
			return
		}
		tid, err := client.StartStandbyThread(ctx, paramsCopy)
		if err != nil || tid == "" {
			return
		}
		d.standbyMu.Lock()
		if client.Alive() {
			d.standbyThreadID = tid
			d.standbySpecKey = specKey
		}
		d.standbyMu.Unlock()
	}()
}

func (d *continueDaemon) handleTurn(conn net.Conn, connReader *bufio.Reader, req continueDaemonRequest, releaseBusy func()) {
	var boundClient *codexrpc.Client
	cleanup := func() {
		if boundClient != nil {
			boundClient.SetHandlers(headless.Handlers{})
			boundClient = nil
		}
		releaseBusy()
	}
	sendErr := func(err error) {
		cleanup()
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "error", Error: err.Error()})
	}

	if err := nativedirs.CachedError("codex"); err != nil {
		sendErr(err)
		return
	}
	prompt, history, err := splitContinuePromptMessages(req.Session.Messages)
	if err != nil {
		sendErr(err)
		return
	}
	promptMsg := req.Session.Messages[len(req.Session.Messages)-1]
	workspace, err := resolveContinueWorkspace(req.Workspace, req.Session.Workspace)
	if err != nil {
		sendErr(err)
		return
	}
	req.Session.Workspace = workspace
	req.Request.Cwd = workspace
	req.Request.Session = ""

	mapped, err := agentparams.Build("codex", agentparams.AppServer, req.Request)
	if err != nil {
		sendErr(err)
		return
	}

	execCtx, cancelExecution := context.WithCancel(context.Background())
	defer cancelExecution()

	var sanitizedHistory []sessions.ProtocolMessage
	if len(history) > 0 {
		sanitizedHistory = sessions.SanitizeProtocolIDs(sessions.SanitizeProtocolToolIDs(sessions.RechainProtocolMessages(fillProtocolMessageTimestamps(history))))
	}
	historyKeys := fingerprintProtocolMessages(sanitizedHistory)
	specKey := continueThreadSpecKey(workspace, req.Request)

	client, stream, err := d.ensureCodexClient(execCtx, mapped, workspace)
	if err != nil {
		sendErr(err)
		return
	}
	boundClient = client
	defer func() {
		if boundClient != nil {
			boundClient.SetHandlers(headless.Handlers{})
		}
	}()

	var (
		threadID      string
		rolloutPath   string
		prefix        int
		runtimePrefix int
		reusedThread  bool
		turnSeq       = 1
	)

	// Path 1: Warm active thread exact continuation or strict prefix append.
	if d.activeThreadID != "" && d.activeSpecKey == specKey &&
		len(historyKeys) >= len(d.activeHistoryKeys) &&
		slices.Equal(historyKeys[:len(d.activeHistoryKeys)], d.activeHistoryKeys) &&
		d.activeRolloutPath != "" {
		if _, statErr := os.Stat(d.activeRolloutPath); statErr == nil {
			tail := sanitizedHistory[len(d.activeHistoryKeys):]
			injectedOK := true
			if len(tail) > 0 {
				items, ok := sessions.SerializeCodexProtocolItems(tail)
				if !ok {
					injectedOK = false
				} else if err := client.InjectItems(execCtx, d.activeThreadID, items); err != nil {
					injectedOK = false
					d.invalidateActive()
				}
			}
			if injectedOK {
				if before, parseErr := sessions.ParseNativeProtocolFile("codex", d.activeRolloutPath); parseErr == nil {
					threadID = d.activeThreadID
					rolloutPath = d.activeRolloutPath
					prefix = len(before.Messages)
					runtimePrefix = len(before.RuntimeEvents)
					reusedThread = true
					turnSeq = d.activeTurnSeq + 1
					client.SetActiveThread(threadID)
					d.statsMu.Lock()
					d.stats.WarmHits++
					if len(tail) > 0 {
						d.stats.InjectAppends++
					}
					d.statsMu.Unlock()
				}
			}
		}
	}

	// Path 2: Pre-warmed standby thread on prefix miss (fresh rebuild / chat switch).
	if threadID == "" {
		if standbyID := d.claimStandby(specKey); standbyID != "" {
			items, ok := sessions.SerializeCodexProtocolItems(sanitizedHistory)
			if ok {
				if err := client.InjectItems(execCtx, standbyID, items); err == nil {
					path, findErr := d.app.continueSessionFile("codex", workspace, standbyID)
					if len(items) == 0 {
						threadID = standbyID
						rolloutPath = path
						prefix = 0
						runtimePrefix = 0
						client.SetActiveThread(threadID)
						d.statsMu.Lock()
						d.stats.StandbyHits++
						d.statsMu.Unlock()
					} else if findErr == nil {
						if before, parseErr := sessions.ParseNativeProtocolFile("codex", path); parseErr == nil {
							threadID = standbyID
							rolloutPath = path
							prefix = len(before.Messages)
							runtimePrefix = len(before.RuntimeEvents)
							client.SetActiveThread(threadID)
							d.statsMu.Lock()
							d.stats.StandbyHits++
							d.statsMu.Unlock()
						}
					}
				}
			}
		}
	}

	// Path 3: Cold / fallback native rollout write + thread/resume on persistent client.
	if threadID == "" {
		token := ""
		if len(sanitizedHistory) > 0 {
			imported := req.Session
			imported.Messages = sanitizedHistory
			imported.MessageCount = len(imported.Messages)
			token, err = d.app.writeProtocolResumeSession(execCtx, imported, "codex", req.Request)
			if err != nil {
				sendErr(err)
				return
			}
			importPath, err := d.app.continueSessionFile("codex", workspace, token)
			if err != nil {
				sendErr(err)
				return
			}
			before, err := sessions.ParseNativeProtocolFile("codex", importPath)
			if err != nil {
				sendErr(err)
				return
			}
			prefix = len(before.Messages)
			runtimePrefix = len(before.RuntimeEvents)
			rolloutPath = importPath
		}
		openedID, err := client.OpenThread(execCtx, token, mapped.Params)
		if err != nil {
			d.invalidateActive()
			sendErr(fmt.Errorf("codex execution failed: %s", runtime.RedactSecrets(err.Error())))
			return
		}
		threadID = openedID
		d.statsMu.Lock()
		d.stats.ColdResumes++
		d.statsMu.Unlock()
	}

	frameW := &daemonFrameWriter{w: conn}
	var streamWriter *continueStreamWriter
	var duplexCtrl *duplexController
	if req.Stream {
		streamWriter = newContinueStreamWriter(frameW)
		defer streamWriter.Close()
	}
	turnDone := make(chan struct{})
	defer close(turnDone)
	if req.Duplex {
		duplexCtrl = newDuplexController(execCtx, cancelExecution, streamWriter)
		defer duplexCtrl.close()
		// Wrap connReader so client disconnect (socket EOF before turn completion)
		// cancels the in-flight turn while forwarding steer/cancel frames cleanly.
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			for {
				line, readErr := connReader.ReadBytes('\n')
				if len(line) > 0 {
					if _, wErr := pw.Write(line); wErr != nil {
						return
					}
				}
				if readErr != nil {
					select {
					case <-turnDone:
					default:
						cancelExecution()
					}
					return
				}
			}
		}()
		duplexCtrl.start(bufio.NewReader(pr))
	} else {
		// Monitor socket EOF so client SIGTERM cancels the in-flight turn.
		go func() {
			var buf [1]byte
			_, _ = connReader.Read(buf[:])
			select {
			case <-turnDone:
			default:
				cancelExecution()
			}
		}()
	}

	turnRunID := continueRunID("codex", threadID, threadID)
	if reusedThread && turnSeq > 1 {
		turnRunID = fmt.Sprintf("%s-t%d", turnRunID, turnSeq)
	}
	var transcriptStream *continueTranscriptStream
	if req.Stream {
		transcriptStream = newContinueTranscriptStream(d.app, streamWriter, "codex", req.Request.Model, workspace, threadID, prefix, cancelExecution)
		transcriptStream.runIDOverride = turnRunID
		transcriptStream.Wake(threadID)
	}

	var handlers headless.Handlers
	if transcriptStream != nil {
		handlers.OnLine = func(line string) { _, _ = transcriptStream.Write([]byte(line + "\n")) }
		handlers.OnSession = transcriptStream.Wake
	}
	client.SetHandlers(handlers)

	var onReady func()
	if duplexCtrl != nil {
		onReady = func() { duplexCtrl.activate(client.Steer, client.Cancel) }
	}

	res, turnErr := client.Turn(execCtx, prompt, onReady)
	if duplexCtrl != nil {
		duplexCtrl.deactivate()
	}
	if transcriptStream != nil {
		if stopErr := transcriptStream.stop(); stopErr != nil {
			d.invalidateActive()
			sendErr(stopErr)
			return
		}
	}
	if execCtx.Err() != nil {
		d.invalidateActive()
		sendErr(fmt.Errorf("session continue cancelled: %w", execCtx.Err()))
		return
	}
	if res.Cancelled {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex turn failed: native turn cancelled"))
		return
	}
	if res.Failure != "" {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex turn failed: %s", runtime.RedactSecrets(res.Failure)))
		return
	}
	if turnErr != nil {
		d.invalidateActive()
		msg := fmt.Sprintf("codex execution failed: %s", runtime.RedactSecrets(turnErr.Error()))
		if stderr := runtime.RedactSecrets(strings.TrimSpace(stream.Stderr())); stderr != "" && !strings.Contains(turnErr.Error(), "stderr:") {
			msg += "; stderr: " + stderr
		}
		sendErr(errors.New(msg))
		return
	}
	if !res.Completed {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex exited without completing the turn"))
		return
	}
	resultToken := res.SessionID
	if resultToken == "" {
		resultToken = threadID
	}
	if resultToken == "" {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex reported no native session for the turn"))
		return
	}

	resultPath := rolloutPath
	if resultPath == "" || resultToken != threadID {
		resultPath, err = d.app.continueSessionFile("codex", workspace, resultToken)
		if err != nil {
			d.invalidateActive()
			sendErr(err)
			return
		}
	}
	full, err := sessions.ParseNativeProtocolFile("codex", resultPath)
	if err != nil {
		d.invalidateActive()
		sendErr(err)
		return
	}
	if len(full.Messages) < prefix {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex recorded fewer entries (%d) than the imported history (%d)", len(full.Messages), prefix))
		return
	}
	delta := continueDeltaMessages(full.Messages, prefix)
	if len(delta) == 0 {
		d.invalidateActive()
		sendErr(fmt.Errorf("codex completed the turn but recorded no new entries"))
		return
	}

	runID := turnRunID
	if runID == "" {
		runID = continueRunID("codex", resultToken, resultToken)
	}
	delta, runtimeEvents := namespaceProtocolDelta(delta, full.RuntimeEvents, runtimePrefix, runID)

	out := sessions.ProtocolSession{
		ProtocolVersion: transcript.ProtocolVersion,
		ID:              resultToken,
		Provider:        "codex",
		Workspace:       workspace,
		StartedAt:       full.StartedAt,
		UpdatedAt:       full.UpdatedAt,
		MessageCount:    len(delta),
		Source:          "continue",
		Messages:        delta,
		RuntimeEvents:   runtimeEvents,
	}
	if out.ID == "" {
		out.ID = full.ID
	}

	// Record exact warm thread history for subsequent turns, then pre-warm 1 standby thread.
	d.activeThreadID = resultToken
	d.activeRolloutPath = resultPath
	d.activeSpecKey = specKey
	d.activeTurnSeq = turnSeq
	nextHistory := make([]sessions.ProtocolMessage, 0, len(sanitizedHistory)+1+len(delta))
	nextHistory = append(nextHistory, sanitizedHistory...)
	nextHistory = append(nextHistory, promptMsg)
	nextHistory = append(nextHistory, delta...)
	sanitizedNext := sessions.SanitizeProtocolIDs(sessions.SanitizeProtocolToolIDs(sessions.RechainProtocolMessages(fillProtocolMessageTimestamps(nextHistory))))
	d.activeHistoryKeys = fingerprintProtocolMessages(sanitizedNext)
	d.warmStandbyAsync(client, specKey, mapped.Params)

	if req.Stream {
		if err := transcriptStream.finish(out); err != nil {
			sendErr(err)
			return
		}
		cleanup()
		_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "done"})
		return
	}
	var buf bytes.Buffer
	if err := writeStructured(&buf, out, req.Output); err != nil {
		sendErr(err)
		return
	}
	encoded, _ := json.Marshal(buf.String())
	_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "output", Data: encoded})
	cleanup()
	_ = writeDaemonFrame(conn, continueDaemonFrame{Kind: "done"})
}
