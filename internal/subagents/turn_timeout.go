package subagents

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

const (
	DefaultForceKillGrace = 120 * time.Second
	MaxTurnTimeoutSeconds = 86400
)

func validateTurnTimeout(seconds int64) error {
	if seconds < 1 || seconds > MaxTurnTimeoutSeconds {
		return fmt.Errorf("timeout_seconds must be an integer from 1 to %d", MaxTurnTimeoutSeconds)
	}
	return nil
}

// A turnTimeout also serves as the generation token for native completion and
// timer callbacks. All fields except settled are guarded by Daemon.mu.
type turnTimeout struct {
	steer, cancel, kill *time.Timer
	settled             atomic.Bool
	disarmed            bool
	timedOut            bool
	cancelRequested     bool
	discarded           int
	pending             int
	ready               bool
	promptStarted       bool
}

func (d *Daemon) armTurnLocked(turn *turnTimeout, state *headlessState) {
	seconds := d.agent.TimeoutSeconds
	if seconds <= 0 {
		// Legacy agents did not have a timeout. An explicit send can set one.
		return
	}
	timeout := time.Duration(seconds) * time.Second
	remaining := timeout / 5
	turn.steer = time.AfterFunc(timeout-remaining, func() {
		d.steerForTimeout(turn, state, seconds, remaining)
	})
	turn.cancel = time.AfterFunc(timeout, func() {
		d.cancelForTimeout(turn, state)
	})
}

func (d *Daemon) disarmTurnLocked() {
	if turn := d.turn; turn != nil && !turn.disarmed {
		turn.disarmed = true
		for _, timer := range []*time.Timer{turn.steer, turn.cancel, turn.kill} {
			if timer != nil {
				timer.Stop()
			}
		}
	}
}

func (d *Daemon) activeTimeoutLocked(turn *turnTimeout) bool {
	return d.turn == turn && d.running && !d.stopping && !turn.disarmed && !turn.settled.Load()
}

func (d *Daemon) steerForTimeout(turn *turnTimeout, state *headlessState, seconds int64, remaining time.Duration) {
	d.mu.Lock()
	if !d.activeTimeoutLocked(turn) || turn.timedOut || !turn.ready {
		d.mu.Unlock()
		return
	}
	finish := d.beginTimeoutCallLocked(turn)
	d.mu.Unlock()
	defer finish()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	message := fmt.Sprintf("This turn has reached 80%% of its timeout (%.1f seconds remaining out of %d seconds). Please wrap up or report your current progress now.", remaining.Seconds(), seconds)
	if _, err := state.session.Steer(ctx, steerPrefix+message); err != nil {
		d.debugf("turn timeout steer: %v", err)
	}
}

func (d *Daemon) cancelForTimeout(turn *turnTimeout, state *headlessState) {
	d.mu.Lock()
	if !d.activeTimeoutLocked(turn) || turn.timedOut {
		d.mu.Unlock()
		return
	}
	turn.timedOut = true
	turn.discarded = len(d.queue)
	d.queue = nil
	turn.steer.Stop()
	grace := d.ForceKillGrace
	if grace <= 0 {
		grace = DefaultForceKillGrace
	}
	turn.kill = time.AfterFunc(grace, func() { d.forceKillForTimeout(turn, grace) })
	if !turn.promptStarted {
		d.mu.Unlock()
		return
	}
	turn.cancelRequested = true
	finish := d.beginTimeoutCallLocked(turn)
	d.mu.Unlock()
	defer finish()

	if err := state.session.Cancel(); err != nil {
		d.mu.Lock()
		if d.turn == turn && d.running && !turn.settled.Load() {
			turn.cancelRequested = false
		}
		d.mu.Unlock()
		d.debugf("turn timeout cancel: %v", err)
	}
}

func (d *Daemon) forceKillForTimeout(turn *turnTimeout, grace time.Duration) {
	d.mu.Lock()
	if !d.activeTimeoutLocked(turn) {
		d.mu.Unlock()
		return
	}
	d.disarmTurnLocked()
	d.queue = nil
	d.stopping = true
	d.running = false
	d.proc.stream.Kill()
	d.appendReportLocked(Event{
		Status:  "failed",
		Failure: fmt.Sprintf("ExternalSubagent reached its turn timeout and did not stop within the %g-second force-kill grace period. The native process was forcibly terminated and the session cannot resume.", grace.Seconds()),
	})
	d.mu.Unlock()
	d.shutdown()
}

// Native actions target the current turn. Keep the generation busy until each
// adapter call returns, so a slow RPC cannot reach a later turn.
func (d *Daemon) beginTimeoutCallLocked(turn *turnTimeout) func() {
	turn.pending++
	return func() {
		d.mu.Lock()
		turn.pending--
		finished := d.turn == turn && turn.pending == 0 && !d.running
		if finished {
			d.turn = nil
		}
		d.mu.Unlock()
		if finished {
			d.deliverQueue()
		}
	}
}

func (d *Daemon) timeoutSendErrorLocked() string {
	if d.timeoutCallsPendingLocked() {
		return "previous turn's timeout action is still finishing; retry shortly"
	}
	if d.turn != nil && d.turn.timedOut {
		return "current turn is being cancelled after reaching its timeout; retry shortly"
	}
	return ""
}

func (d *Daemon) timeoutCallsPendingLocked() bool {
	return !d.running && d.turn != nil && d.turn.pending > 0
}
