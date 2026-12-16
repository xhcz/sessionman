package subagents

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xhcz/sessionman/internal/presets"
)

func peerServer(env *testEnv) *Server {
	return &Server{
		Home: env.home, Cwd: env.cwd, ctx: env.server.ctx,
		connectionID: "connection-peer", ownerID: env.server.ownerID,
		ownerPID: env.server.ownerPID, SpawnDaemon: env.server.SpawnDaemon,
	}
}

func TestPeerFirstTurnAdmission(t *testing.T) {
	env := newTestEnv(t, presets.Preset{
		Name: "worker", Agent: "pi", Model: "fixture/model", Description: "worker",
	}, []fakeTurnScript{{reply: "first turn settled"}}, time.Minute)
	peer := peerServer(env)
	peer.SpawnDaemon = func(string) error { return fmt.Errorf("peer tried to spawn the initial daemon") }
	published, listening := make(chan string, 1), make(chan error, 1)
	listen, admit := make(chan struct{}), make(chan struct{})
	env.server.SpawnDaemon = func(dir string) error {
		published <- dir
		select {
		case <-listen:
		case <-env.server.ctx.Done():
			return env.server.ctx.Err()
		}
		err := spawnTestDaemon(dir, env)
		listening <- err
		if err != nil {
			return err
		}
		select {
		case <-admit:
			return nil
		case <-env.server.ctx.Done():
			return env.server.ctx.Err()
		}
	}
	started := make(chan error, 1)
	go func() {
		_, err := env.server.callStart(json.RawMessage(`{"description":"first","prompt":"first","model":"worker","name":"worker","timeout_seconds":60,"run_in_background":false}`))
		started <- err
	}()
	select {
	case <-published:
	case err := <-started:
		t.Fatalf("start exited before publishing metadata: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("metadata was not published")
	}

	assertStarting := func() {
		t.Helper()
		detail, err := peer.callList(json.RawMessage(`{"task_id":"worker"}`))
		if err != nil || !strings.Contains(detail, "status: starting.") ||
			!strings.Contains(detail, "No report available.\nlast_event_seq=0") {
			t.Fatalf("startup detail: %s (%v)", detail, err)
		}
		for _, call := range []struct {
			tool, input string
		}{
			{"SendExternalSubagentMessage", `{"to":"worker","message":"premature"}`},
			{"TrimExternalSubagent", `{"task_id":"worker"}`},
			{"StopExternalSubagent", `{"task_id":"worker"}`},
		} {
			if _, err := peer.call(call.tool, json.RawMessage(call.input)); err == nil ||
				!strings.Contains(err.Error(), errFirstTurnPending.Error()) {
				t.Fatalf("%s before admission: %v", call.tool, err)
			}
		}
	}
	assertStarting()
	close(listen)
	if err := <-listening; err != nil {
		t.Fatal(err)
	}
	assertStarting()
	close(admit)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	detail, err := peer.callList(json.RawMessage(`{"task_id":"worker"}`))
	if err != nil || !strings.Contains(detail, "first turn settled") {
		t.Fatalf("first report after admission: %s (%v)", detail, err)
	}
}

func spawnTestDaemon(dir string, env *testEnv) error {
	d := &Daemon{Home: env.home, Dir: dir, Runner: env.runner, Linger: time.Minute}
	env.mu.Lock()
	env.daemons = append(env.daemons, d)
	env.mu.Unlock()
	go func() { _ = RunDaemon(d) }()
	meta, err := ReadMeta(dir)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := controlCall(meta.Socket, controlRequest{Op: "status"}); err == nil {
			return nil
		}
		select {
		case <-env.server.ctx.Done():
			return env.server.ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return fmt.Errorf("daemon socket never became ready")
}

func TestPeerTrimColdRecovery(t *testing.T) {
	var turns []fakeTurnScript
	for i := 1; i <= 7; i++ {
		turns = append(turns, fakeTurnScript{reply: fmt.Sprintf("reply %d", i)})
	}
	env := newTestEnv(t, presets.Preset{
		Name: "worker", Agent: "pi", Model: "fixture/model", Description: "worker",
	}, turns, time.Minute)
	peer := peerServer(env)
	if _, err := env.server.callStart(json.RawMessage(`{"description":"first","prompt":"first","model":"worker","name":"worker","timeout_seconds":60,"run_in_background":false}`)); err != nil {
		t.Fatal(err)
	}
	a, err := env.server.target("worker")
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 6; i++ {
		raw, _ := json.Marshal(map[string]string{"to": a.ID, "message": fmt.Sprintf("turn %d", i)})
		if _, err := env.server.callSend(raw); err != nil {
			t.Fatal(err)
		}
		waitForReports(t, a.Dir, i)
	}
	if out, err := peer.callTrim(json.RawMessage(`{"task_id":"worker"}`)); err != nil || !strings.Contains(out, "trimmed successfully") {
		t.Fatalf("peer trim: %s (%v)", out, err)
	}
	env.mu.Lock()
	daemon := env.daemons[0]
	env.mu.Unlock()
	daemon.shutdown()
	deadline := time.Now().Add(5 * time.Second)
	for {
		lock, err := lockDaemon(a.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if lock != nil {
			_ = lock.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("trimmed daemon did not go cold")
		}
		time.Sleep(10 * time.Millisecond)
	}
	meta, err := ReadMeta(a.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.server.callSend(json.RawMessage(`{"to":"worker","message":"resume after peer trim"}`)); err != nil {
		t.Fatal(err)
	}
	waitForReports(t, a.Dir, 7)
	plans := env.runner.recordedPlans()
	if got := flagValue(plans[len(plans)-1].Args, "--session"); got == "" || got != meta.Session {
		t.Fatalf("cold resume session = %q, want %q", got, meta.Session)
	}
}
