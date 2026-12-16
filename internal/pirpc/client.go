package pirpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/headless"
	"github.com/xhcz/sessionman/internal/runtime"
)

type Reply struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Command string `json:"command"`
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Data    struct {
		Disposition string `json:"disposition"`
	} `json:"data"`
}

type AssistantMessage struct {
	Text    string
	Usage   json.RawMessage
	Failure string
	Aborted bool
}

func ParseAssistant(raw json.RawMessage, expectedModel string) (AssistantMessage, error) {
	var msg struct {
		Role         string          `json:"role"`
		Provider     string          `json:"provider"`
		Model        string          `json:"model"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
		Usage        json.RawMessage `json:"usage"`
		Content      []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return AssistantMessage{}, err
	}
	if msg.Role != "assistant" {
		return AssistantMessage{}, fmt.Errorf("not an assistant message")
	}
	var parts []string
	for _, b := range msg.Content {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	out := AssistantMessage{Text: strings.Join(parts, "\n"), Usage: msg.Usage}
	if expectedModel != "" && msg.Provider+"/"+msg.Model != expectedModel {
		out.Failure = fmt.Sprintf("Pi returned model %s/%s instead of %s", msg.Provider, msg.Model, expectedModel)
	}
	out.Aborted = msg.StopReason == "aborted"
	if out.Failure == "" && msg.StopReason == "error" {
		out.Failure = msg.ErrorMessage
		if out.Failure == "" {
			out.Failure = msg.StopReason
		}
	}
	return out, nil
}

type Client struct {
	stream    *runtime.Stream
	model     string
	h         headless.Handlers
	sendMu    sync.Mutex
	nextID    uint64
	replyMu   sync.Mutex
	pendingID string
	reply     chan Reply
	closed    chan struct{}
	notesDone chan struct{}

	mu   sync.Mutex
	turn *turn
}

type turn struct {
	done chan struct{}
	res  headless.TurnResult
}

// model is the provider/model the turn must come back from; "" skips the check.
func New(stream *runtime.Stream, model string, h headless.Handlers) *Client {
	c := &Client{
		stream:    stream,
		model:     model,
		h:         h,
		notesDone: make(chan struct{}),
		closed:    make(chan struct{}),
	}
	notes := make(chan string, 256)
	go func() {
		for line := range stream.Lines() {
			var r Reply
			if json.Unmarshal([]byte(line), &r) == nil && r.Type == "response" {
				c.replyMu.Lock()
				if c.reply != nil && r.ID == c.pendingID {
					c.reply <- r
					c.reply = nil
				}
				c.replyMu.Unlock()
			} else {
				notes <- line
			}
		}
		close(c.closed)
		close(notes)
	}()
	go func() {
		for line := range notes {
			if c.h.OnLine != nil {
				c.h.OnLine(line)
			}
			c.observe(line)
		}
		close(c.notesDone)
		if c.h.OnExit != nil {
			c.h.OnExit()
		}
	}()
	return c
}

func (c *Client) Start(context.Context) (string, error) { return "", nil }

func (c *Client) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *Client) observe(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	var ev struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		Message json.RawMessage `json:"message"`
		Aborted bool            `json:"aborted"`
	}
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		if c.h.OnDebug != nil {
			c.h.OnDebug("invalid pi event: %v; raw=%s", err, line)
		}
		return
	}
	if ev.Type == "session" && ev.ID != "" && c.h.OnSession != nil {
		c.h.OnSession(ev.ID)
	}
	c.mu.Lock()
	t := c.turn
	if t == nil {
		c.mu.Unlock()
		return
	}
	var liveUsage json.RawMessage
	switch ev.Type {
	case "session":
		if ev.ID != "" {
			t.res.SessionID = ev.ID
		}
	case "message_end":
		if msg, err := ParseAssistant(ev.Message, c.model); err == nil {
			t.res.Text, t.res.Usage = msg.Text, msg.Usage
			if !msg.Aborted || msg.Failure != "" {
				t.res.Failure = msg.Failure
			}
			t.res.Cancelled = msg.Aborted
			if msg.Failure == "" && len(msg.Usage) > 0 {
				liveUsage = msg.Usage
			}
		}
	case "agent_end":
		t.res.Completed = true
	case "agent_settled":
		t.res.Cancelled = ev.Aborted || t.res.Cancelled
		t.res.Completed = !t.res.Cancelled
		close(t.done)
		c.turn = nil
	}
	onUsage := c.h.OnUsage
	c.mu.Unlock()
	if len(liveUsage) > 0 && onUsage != nil {
		onUsage(liveUsage)
	}
}

// callLocked sends a single command. The read loop only delivers its matching
// response, so a timed-out steer cannot leave a reply for the next command.
func (c *Client) callLocked(ctx context.Context, command, message string) (Reply, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return Reply{}, err
	}
	c.nextID++
	id := strconv.FormatUint(c.nextID, 10)
	reply := make(chan Reply, 1)
	c.replyMu.Lock()
	c.pendingID, c.reply = id, reply
	c.replyMu.Unlock()
	defer func() {
		c.replyMu.Lock()
		c.reply = nil
		c.replyMu.Unlock()
	}()

	line, err := json.Marshal(map[string]string{"id": id, "type": command, "message": message})
	if err != nil {
		return Reply{}, err
	}
	if err := c.stream.WriteLine(string(line)); err != nil {
		return Reply{}, err
	}
	var rep Reply
	select {
	case rep = <-reply:
	case <-c.closed:
		select {
		case rep = <-reply:
		default:
			return Reply{}, headless.ErrExited
		}
	case <-ctx.Done():
		return Reply{}, ctx.Err()
	}
	if rep.Command != command {
		return Reply{}, fmt.Errorf("pi acknowledged %s while awaiting %s", rep.Command, command)
	}
	return rep, nil
}

func (c *Client) prompt(ctx context.Context, message string) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	rep, err := c.callLocked(ctx, "prompt", message)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			c.stream.Kill()
		}
		return fmt.Errorf("pi did not acknowledge prompt: %w", err)
	}
	if !rep.Success {
		return fmt.Errorf("pi prompt failed: %s", runtime.RedactSecrets(rep.Error))
	}
	if rep.Data.Disposition != "started" {
		return fmt.Errorf("pi prompt disposition %q did not start a turn", rep.Data.Disposition)
	}
	return nil
}

// Steer maps Pi's steer response to Steered or Idle without killing the stream on
// context cancellation.
func (c *Client) Steer(ctx context.Context, message string) (string, error) {
	c.mu.Lock()
	t := c.turn
	c.mu.Unlock()
	if t == nil {
		return headless.Idle, nil
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	running := c.turn == t
	c.mu.Unlock()
	if !running || c.isClosed() {
		return headless.Idle, nil
	}
	rep, err := c.callLocked(ctx, "steer", message)
	if err != nil {
		if c.isClosed() {
			return headless.Idle, nil
		}
		return "", err
	}
	if !rep.Success {
		lower := strings.ToLower(rep.Error)
		if strings.Contains(lower, "idle") || strings.Contains(lower, "not running") || strings.Contains(lower, "no active") {
			return headless.Idle, nil
		}
		return "", fmt.Errorf("pi steer failed: %s", runtime.RedactSecrets(rep.Error))
	}
	switch rep.Data.Disposition {
	case "queued":
		return headless.Steered, nil
	case "idle", "promptRequired":
		return headless.Idle, nil
	default:
		return "", fmt.Errorf("pi steer disposition %q did not steer a turn", rep.Data.Disposition)
	}
}

func (c *Client) Cancel() error {
	return c.stream.WriteLine(`{"type":"abort"}`)
}

func (c *Client) Turn(ctx context.Context, prompt string, onReady func()) (headless.TurnResult, error) {
	c.mu.Lock()
	if c.turn != nil {
		c.mu.Unlock()
		return headless.TurnResult{}, fmt.Errorf("pi already has a running turn")
	}
	t := &turn{done: make(chan struct{})}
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

	if err := c.prompt(ctx, prompt); err != nil {
		return fail(err)
	}
	if onReady != nil {
		onReady()
	}
	select {
	case <-t.done:
		c.mu.Lock()
		res := t.res
		c.mu.Unlock()
		return res, nil
	case <-c.notesDone:
		c.mu.Lock()
		res, settled := t.res, c.turn != t
		c.mu.Unlock()
		if settled {
			return res, nil
		}
		return fail(fmt.Errorf("pi %w without completing the turn", headless.ErrExited))
	case <-ctx.Done():
		_ = c.Cancel()
		c.stream.Kill()
		return fail(ctx.Err())
	}
}
