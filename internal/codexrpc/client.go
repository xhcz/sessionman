// Package codexrpc drives one long-lived `codex app-server` process (line-delimited
// JSON-RPC over stdio) as a headless.Session.
package codexrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/runtime"
)

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("(%d): %s", e.Code, runtime.RedactSecrets(e.Message))
}

type reply struct {
	result json.RawMessage
	err    *Error
}

// Options are the thread parameters (cwd, model, config, sandbox...) plus what Start needs
// beyond them: the thread to reopen instead of starting one, and the SessionMan-generated
// hooks file whose hooks must be trusted before the thread loads them.
type Options struct {
	Params    map[string]any
	Resume    string
	HooksFile string
	// KeepAlive keeps the underlying codex app-server alive across multiple
	// turns/threads when explicitly requested by a resident daemon.
	KeepAlive bool
}

type Client struct {
	stream *runtime.Stream
	opts   Options
	closed chan struct{}

	rpcMu   sync.Mutex
	nextID  int
	pending map[int]chan reply

	mu          sync.Mutex
	h           headless.Handlers
	initialized bool
	threadID    string
	turn        *turn
}

type turn struct {
	id            string
	cancelPending bool
	done          chan struct{}
	res           headless.TurnResult
}

func New(stream *runtime.Stream, opts Options, h headless.Handlers) *Client {
	c := &Client{
		stream:  stream,
		h:       h,
		opts:    opts,
		closed:  make(chan struct{}),
		pending: map[int]chan reply{},
	}
	go c.readLoop()
	return c
}

func (c *Client) handlers() headless.Handlers {
	c.mu.Lock()
	h := c.h
	c.mu.Unlock()
	return h
}

// SetHandlers replaces the active event callbacks for subsequent turns on a
// persistent Client.
func (c *Client) SetHandlers(h headless.Handlers) {
	c.mu.Lock()
	c.h = h
	c.mu.Unlock()
}

// SetActiveThread binds the thread targeted by subsequent Turn/Steer/Cancel calls.
func (c *Client) SetActiveThread(threadID string) {
	c.mu.Lock()
	c.threadID = threadID
	c.mu.Unlock()
}

// Alive reports whether the underlying app-server stream is still open.
func (c *Client) Alive() bool {
	select {
	case <-c.closed:
		return false
	default:
		return true
	}
}

func (c *Client) debugf(format string, args ...any) {
	if h := c.handlers(); h.OnDebug != nil {
		h.OnDebug(format, args...)
	}
}

func (c *Client) readLoop() {
	for line := range c.stream.Lines() {
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *Error          `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			c.debugf("invalid codex event: %v; raw=%s", err, line)
			continue
		}
		switch {
		case len(env.ID) > 0 && env.Method != "":
			c.answerRequest(env.ID, env.Method)
		case len(env.ID) > 0:
			var id int
			if json.Unmarshal(env.ID, &id) == nil {
				c.rpcMu.Lock()
				ch := c.pending[id]
				delete(c.pending, id)
				c.rpcMu.Unlock()
				if ch != nil {
					ch <- reply{result: env.Result, err: env.Error}
				}
			}
		default:
			if h := c.handlers(); h.OnLine != nil {
				h.OnLine(line)
			}
			c.observe(env.Method, env.Params)
		}
	}
	c.mu.Lock()
	close(c.closed)
	onExit := c.h.OnExit
	c.mu.Unlock()
	if onExit != nil {
		onExit()
	}
}

// Approvals cannot be answered interactively in a headless run; declining keeps the turn alive.
func (c *Client) answerRequest(id json.RawMessage, method string) {
	resp := map[string]any{"id": id}
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		resp["result"] = map[string]any{"decision": "decline"}
	default:
		resp["error"] = map[string]any{"code": -32601, "message": "interactive client request unavailable in a headless run: " + method}
	}
	raw, _ := json.Marshal(resp)
	if err := c.stream.WriteLine(string(raw)); err != nil {
		c.debugf("codex client response failed: %v", err)
	}
}

func (c *Client) observe(method string, raw json.RawMessage) {
	var p struct {
		ThreadID string `json:"threadId"`
		Turn     struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
		Item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
		TokenUsage struct {
			Last json.RawMessage `json:"last"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.turn
	if t == nil || (p.ThreadID != "" && p.ThreadID != c.threadID) {
		return
	}
	switch method {
	case "turn/started":
		c.setTurnIDLocked(t, p.Turn.ID)
	case "item/completed":
		if p.Item.Type == "agentMessage" {
			t.res.Text = p.Item.Text
		}
	case "thread/tokenUsage/updated":
		if len(p.TokenUsage.Last) > 0 {
			t.res.Usage = p.TokenUsage.Last
			if onUsage := c.h.OnUsage; onUsage != nil {
				usageCopy := append(json.RawMessage(nil), p.TokenUsage.Last...)
				c.mu.Unlock()
				onUsage(usageCopy)
				c.mu.Lock()
			}
			return
		}
	case "turn/completed":
		if t.id != "" && p.Turn.ID != t.id {
			return
		}
		switch p.Turn.Status {
		case "completed":
			t.res.Completed = true
		case "interrupted":
			t.res.Cancelled = true
		default:
			t.res.Failure = p.Turn.Error.Message
			if t.res.Failure == "" {
				t.res.Failure = "turn " + p.Turn.Status
			}
		}
		close(t.done)
		c.turn = nil
	}
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.rpcMu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.rpcMu.Unlock()
	defer func() { c.rpcMu.Lock(); delete(c.pending, id); c.rpcMu.Unlock() }()
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if err := c.stream.WriteLine(string(raw)); err != nil {
		return nil, fmt.Errorf("codex app-server write: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	select {
	case rep := <-ch:
		if rep.err != nil {
			return nil, fmt.Errorf("codex %s failed %w", method, rep.err)
		}
		return rep.result, nil
	case <-c.closed:
		return nil, fmt.Errorf("codex app-server exited while awaiting %s", method)
	case <-ctx.Done():
		return nil, fmt.Errorf("codex app-server did not answer %s: %w", method, ctx.Err())
	}
}

// Initialize performs the one-time app-server handshake and hook trust setup.
func (c *Client) Initialize(ctx context.Context) error {
	c.mu.Lock()
	already := c.initialized
	c.mu.Unlock()
	if already {
		return nil
	}
	if _, err := c.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "sessionman", "title": "SessionMan", "version": "1.0"}}); err != nil {
		return err
	}
	if err := c.trustHooks(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	c.initialized = true
	c.mu.Unlock()
	return nil
}

// OpenThread starts a fresh thread (when resumeID is empty) or resumes an
// existing rollout thread, binding it as the Client's active thread.
func (c *Client) OpenThread(ctx context.Context, resumeID string, baseParams map[string]any) (string, error) {
	id, err := c.openThread(ctx, resumeID, baseParams)
	if err != nil {
		return "", err
	}
	c.SetActiveThread(id)
	return id, nil
}

// StartStandbyThread creates a fresh thread on the running app-server without
// disturbing the Client's active thread ID.
func (c *Client) StartStandbyThread(ctx context.Context, baseParams map[string]any) (string, error) {
	return c.openThread(ctx, "", baseParams)
}

func (c *Client) openThread(ctx context.Context, resumeID string, baseParams map[string]any) (string, error) {
	method, params := "thread/start", baseParams
	if resumeID != "" {
		method = "thread/resume"
		params = map[string]any{"threadId": resumeID, "excludeTurns": true}
		for k, v := range baseParams {
			params[k] = v
		}
	}
	raw, err := c.call(ctx, method, params)
	if err != nil {
		return "", err
	}
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("invalid codex %s response: %w", method, err)
	}
	if res.Thread.ID == "" || (resumeID != "" && res.Thread.ID != resumeID) {
		return "", fmt.Errorf("codex returned an unexpected native session; no replacement accepted")
	}
	return res.Thread.ID, nil
}

// InjectItems appends raw Codex Responses API items into the specified thread's
// model-visible history and rollout log.
func (c *Client) InjectItems(ctx context.Context, threadID string, items []map[string]any) error {
	if len(items) == 0 {
		return nil
	}
	if threadID == "" {
		return fmt.Errorf("codex thread/inject_items requires a threadId")
	}
	_, err := c.call(ctx, "thread/inject_items", map[string]any{
		"threadId": threadID,
		"items":    items,
	})
	return err
}

func (c *Client) Start(ctx context.Context) (string, error) {
	if err := c.Initialize(ctx); err != nil {
		return "", err
	}
	return c.OpenThread(ctx, c.opts.Resume, c.opts.Params)
}

// The app-server ignores --dangerously-bypass-hook-trust, so hooks SessionMan generated into
// the native home stay untrusted (and never run) until their hash is recorded as trusted.
func (c *Client) trustHooks(ctx context.Context) error {
	if c.opts.HooksFile == "" {
		return nil
	}
	cwd, _ := c.opts.Params["cwd"].(string)
	raw, err := c.call(ctx, "hooks/list", map[string]any{"cwds": []string{cwd}})
	if err != nil {
		return err
	}
	var list struct {
		Data []struct {
			Hooks []struct {
				Key         string `json:"key"`
				CurrentHash string `json:"currentHash"`
				TrustStatus string `json:"trustStatus"`
				SourcePath  string `json:"sourcePath"`
			} `json:"hooks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("invalid codex hooks/list response: %w", err)
	}
	var edits []map[string]any
	for _, entry := range list.Data {
		for _, hook := range entry.Hooks {
			if hook.TrustStatus != "trusted" && filepath.Clean(hook.SourcePath) == filepath.Clean(c.opts.HooksFile) {
				edits = append(edits, map[string]any{"keyPath": "hooks.state." + strconv.Quote(hook.Key) + ".trusted_hash", "value": hook.CurrentHash, "mergeStrategy": "replace"})
			}
		}
	}
	if len(edits) == 0 {
		return nil
	}
	_, err = c.call(ctx, "config/batchWrite", map[string]any{"edits": edits, "reloadUserConfig": true})
	return err
}

func input(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text}}
}

func (c *Client) Turn(ctx context.Context, prompt string, onReady func()) (headless.TurnResult, error) {
	c.mu.Lock()
	if c.turn != nil {
		c.mu.Unlock()
		return headless.TurnResult{}, fmt.Errorf("codex already has a running turn")
	}
	thread := c.threadID
	t := &turn{done: make(chan struct{}), res: headless.TurnResult{SessionID: thread}}
	c.turn = t
	c.mu.Unlock()
	fail := func(err error) (headless.TurnResult, error) {
		c.mu.Lock()
		if c.turn == t {
			c.turn = nil
		}
		c.mu.Unlock()
		return headless.TurnResult{}, err
	}

	raw, err := c.call(ctx, "turn/start", map[string]any{"threadId": thread, "input": input(prompt)})
	if err != nil {
		return fail(err)
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(raw, &started)
	c.mu.Lock()
	if c.turn == t {
		c.setTurnIDLocked(t, started.Turn.ID)
	}
	c.mu.Unlock()
	if onReady != nil {
		onReady()
	}
	select {
	case <-t.done:
		c.mu.Lock()
		res := t.res
		c.mu.Unlock()
		return res, nil
	case <-c.closed:
		return fail(fmt.Errorf("codex app-server %w without completing the turn; stderr: %s", headless.ErrExited, runtime.RedactSecrets(strings.TrimSpace(c.stream.Stderr()))))
	case <-ctx.Done():
		if c.opts.KeepAlive {
			_ = c.Cancel()
			select {
			case <-t.done:
			case <-c.closed:
			case <-time.After(2 * time.Second):
				c.stream.Kill()
			}
			return fail(ctx.Err())
		}
		c.stream.Kill()
		return fail(ctx.Err())
	}
}

func (c *Client) active() (thread, turnID string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turn == nil || c.turn.id == "" {
		return "", "", false
	}
	return c.threadID, c.turn.id, true
}

func (c *Client) Steer(ctx context.Context, message string) (string, error) {
	thread, id, ok := c.active()
	if !ok {
		return headless.Idle, nil
	}
	_, err := c.call(ctx, "turn/steer", map[string]any{"threadId": thread, "expectedTurnId": id, "input": input(message)})
	if err == nil {
		return headless.Steered, nil
	}
	var rpcErr *Error
	if errors.As(err, &rpcErr) && rpcErr.Code == -32600 && (strings.Contains(rpcErr.Message, "no active turn") || strings.Contains(rpcErr.Message, "expected active turn")) {
		return headless.Idle, nil
	}
	if _, _, still := c.active(); !still {
		return headless.Idle, nil
	}
	return "", err
}

func (c *Client) setTurnIDLocked(t *turn, id string) {
	if t.id != "" || id == "" {
		return
	}
	t.id = id
	if t.cancelPending {
		t.cancelPending = false
		thread := c.threadID
		// The read loop can learn the ID from turn/started and must stay free
		// to receive the interrupt response.
		go func() {
			if err := c.interrupt(thread, id); err != nil {
				c.debugf("codex deferred interrupt: %v", err)
			}
		}()
	}
}

func (c *Client) Cancel() error {
	c.mu.Lock()
	t := c.turn
	if t == nil {
		c.mu.Unlock()
		return nil
	}
	thread, id := c.threadID, t.id
	if id == "" {
		t.cancelPending = true
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	return c.interrupt(thread, id)
}

func (c *Client) interrupt(thread, id string) error {
	_, err := c.call(context.Background(), "turn/interrupt", map[string]any{"threadId": thread, "turnId": id})
	return err
}
