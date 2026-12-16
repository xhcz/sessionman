package subagents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhcz/sessionman/internal/agentparams"
	"github.com/xhcz/sessionman/internal/drivers"
	"github.com/xhcz/sessionman/internal/nativedirs"
	"github.com/xhcz/sessionman/internal/offload"
	"github.com/xhcz/sessionman/internal/presets"
	"github.com/xhcz/sessionman/internal/runtime"
	"github.com/xhcz/sessionman/internal/sessions"
)

type trimNativeStore struct {
	claudeProjectsDir string
	codexSessionsHome string
	codexEnv          map[string]string
	agyAppDataDir     string
}

func (d *Daemon) logTrimGC(err error) {
	if err != nil {
		d.debugf("trim history gc failed: %v", err)
	}
}

func (d *Daemon) trim() controlResponse {
	d.mu.Lock()
	if d.meta.FirstTurnPending {
		d.mu.Unlock()
		return controlResponse{Error: errFirstTurnPending.Error()}
	}
	if d.stopping {
		d.mu.Unlock()
		return controlResponse{Error: "daemon is stopping"}
	}
	if d.trimming {
		d.mu.Unlock()
		return controlResponse{Error: "trim is already in progress"}
	}
	if d.running || len(d.queue) > 0 {
		id := d.agent.ID
		d.mu.Unlock()
		return controlResponse{Error: fmt.Sprintf("ExternalSubagent %s is currently running; wait for the current turn to finish before calling TrimExternalSubagent", id)}
	}
	if d.lastStatus == "failed" || d.lastStatus == "cancelled" {
		id, status := d.agent.ID, d.lastStatus
		d.mu.Unlock()
		return controlResponse{Error: fmt.Sprintf("ExternalSubagent %s cannot be trimmed after %s", id, status)}
	}
	if d.agent.Session == "" {
		id := d.agent.ID
		d.mu.Unlock()
		return controlResponse{Error: fmt.Sprintf("ExternalSubagent %s has no session to trim yet", id)}
	}
	if err := d.preStartLocked(); err != nil {
		d.mu.Unlock()
		return controlResponse{Error: err.Error()}
	}
	d.trimming = true
	if d.linger != nil {
		d.linger.Stop()
	}
	proc := d.proc
	agentID := d.agent.ID
	preset := d.agent.Option
	agentKind := preset.Agent
	mode := d.agent.Mode
	cwd := d.agent.Cwd
	session := d.agent.Session
	nativeID := d.agent.NativeID
	ctxTokens := d.contextTokens
	threshold := preset.EffectiveOptimalContextTokens()
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		d.trimming = false
		if !d.stopping {
			d.resetLingerLocked()
		}
		d.mu.Unlock()
	}()

	// Cleanly shut down any lingering idle native process so it flushes its
	// transcript and the next round cold-resumes the newly trimmed session.
	if proc != nil {
		_ = proc.stream.CloseStdin()
		select {
		case <-proc.done:
		case <-time.After(5 * time.Second):
			proc.stream.Kill()
			<-proc.done
		}
	}

	store, err := resolveTrimStore(agentKind, preset, d.Home)
	if err != nil {
		return controlResponse{Error: fmt.Sprintf("resolve %s native store: %v", agentKind, err)}
	}

	nativePath, err := locateTrimSessionFile(agentKind, store, cwd, session)
	if err != nil {
		return controlResponse{Error: fmt.Sprintf("locate %s session %s: %v", agentKind, session, err)}
	}

	detail, err := sessions.ParseNativeSessionFile(agentKind, nativePath)
	if err != nil {
		return controlResponse{Error: fmt.Sprintf("parse %s session %s: %v", agentKind, nativePath, err)}
	}

	res, err := offload.AutoTrim(detail, d.Home, d.logTrimGC)
	if err != nil {
		return controlResponse{Error: fmt.Sprintf("auto-trim %s session: %v", agentKind, err)}
	}

	if !res.Offloaded {
		return controlResponse{
			Trimmed:              false,
			TurnsBefore:          res.TurnsBefore,
			TurnsAfter:           res.TurnsAfter,
			SessionID:            nativeID,
			ContextTokens:        ctxTokens,
			OptimalContextTokens: threshold,
			Notice: fmt.Sprintf("Session has %d user turns (Auto-Trim keeps head %d + tail %d, so at least %d user turns are required); nothing to offload.",
				res.TurnsBefore, offload.HeadUsers, offload.TailUsers, offload.HeadUsers+offload.TailUsers+1),
		}
	}

	newSession, newNativeID, err := d.materializeTrimmedSession(agentKind, agentID, preset, mode, cwd, nativePath, store, res.Session)
	if err != nil {
		return controlResponse{Error: fmt.Sprintf("write trimmed %s session: %v", agentKind, err)}
	}

	d.mu.Lock()
	if d.stopping {
		d.mu.Unlock()
		return controlResponse{Error: "daemon is stopping"}
	}
	d.agent.Session = newSession
	d.agent.NativeID = newNativeID
	d.contextTokens = 0
	d.contextNotifiedStep = 0
	d.persistMetaLocked()
	d.mu.Unlock()

	return controlResponse{
		Trimmed:              true,
		TurnsBefore:          res.TurnsBefore,
		TurnsAfter:           res.TurnsAfter,
		OffloadedTurns:       res.OffloadedTurns,
		OffloadPath:          res.OffloadPath,
		SessionID:            newNativeID,
		OptimalContextTokens: threshold,
	}
}

func resolveTrimStore(agent string, preset presets.Preset, home string) (trimNativeStore, error) {
	var store trimNativeStore
	if agent == "pi" {
		return store, nil
	}

	var ad *nativedirs.AgentDirs
	if os.Getenv("SM_CONFIG_DIR") == "" && preset.EffectiveUnifiedConfig() && home != "" {
		configDir := filepath.Join(home, ".sessionman", "config")
		resolved, err := nativedirs.Resolve(agent, nativedirs.Dirs{
			SessionDir: os.Getenv("SM_SESSION_DIR"),
			ConfigDir:  configDir,
		})
		if err != nil {
			return store, err
		}
		if err := nativedirs.Prepare(resolved); err != nil {
			return store, err
		}
		ad = resolved
	}

	switch agent {
	case "claude":
		if ad != nil && len(ad.SessionRoots) > 0 {
			store.claudeProjectsDir = ad.SessionRoots[0]
		} else if cached := nativedirs.Cached("claude"); cached != nil && len(cached.SessionRoots) > 0 {
			store.claudeProjectsDir = cached.SessionRoots[0]
		} else if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			store.claudeProjectsDir = filepath.Join(dir, "projects")
		} else {
			userHome, _ := os.UserHomeDir()
			if userHome == "" {
				userHome = home
			}
			store.claudeProjectsDir = filepath.Join(userHome, ".claude", "projects")
		}
	case "codex":
		if ad != nil {
			store.codexEnv = nativedirs.MergeEnv(ad)
			if len(ad.SessionRoots) > 0 {
				store.codexSessionsHome = filepath.Dir(ad.SessionRoots[0])
			} else if v := ad.Env["CODEX_HOME"]; v != "" {
				store.codexSessionsHome = v
			}
		}
		if store.codexSessionsHome == "" {
			if cached := nativedirs.Cached("codex"); cached != nil && len(cached.SessionRoots) > 0 {
				store.codexSessionsHome = filepath.Dir(cached.SessionRoots[0])
			} else {
				store.codexSessionsHome = nativedirs.CodexHome()
			}
		}
	case "agy":
		if ad != nil && ad.AppDataDir != "" {
			store.agyAppDataDir = ad.AppDataDir
		} else if ad != nil && len(ad.SessionRoots) > 0 {
			store.agyAppDataDir = ad.SessionRoots[0]
		} else {
			userHome, _ := os.UserHomeDir()
			if userHome == "" {
				userHome = home
			}
			store.agyAppDataDir = nativedirs.AgyAppDataDir(userHome)
		}
	}
	return store, nil
}

func locateTrimSessionFile(agent string, store trimNativeStore, cwd, session string) (string, error) {
	switch agent {
	case "claude":
		candidates := []string{
			filepath.Join(store.claudeProjectsDir, strings.ReplaceAll(cwd, "/", "-"), session+".jsonl"),
		}
		if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != cwd {
			candidates = append(candidates, filepath.Join(store.claudeProjectsDir, strings.ReplaceAll(resolved, "/", "-"), session+".jsonl"))
		}
		for _, candidate := range candidates {
			if _, err := os.Stat(candidate); err == nil {
				return candidate, nil
			}
		}
		matches, _ := filepath.Glob(filepath.Join(store.claudeProjectsDir, "*", session+".jsonl"))
		if len(matches) == 1 {
			return matches[0], nil
		}
		return "", fmt.Errorf("session file not found in %s", store.claudeProjectsDir)
	case "codex":
		return sessions.FindCodexRollout(store.codexSessionsHome, session)
	case "agy":
		path := filepath.Join(store.agyAppDataDir, "conversations", session+".db")
		if _, err := os.Stat(path); err != nil {
			return "", err
		}
		return path, nil
	case "pi":
		if _, err := os.Stat(session); err != nil {
			return "", err
		}
		return session, nil
	default:
		return "", fmt.Errorf("unsupported agent %q for trim", agent)
	}
}

func (d *Daemon) materializeTrimmedSession(agent, agentID string, preset presets.Preset, mode, cwd, nativePath string, store trimNativeStore, trimmed sessions.Session) (newSession, newNativeID string, err error) {
	if trimmed.Workspace == "" {
		trimmed.Workspace = cwd
	}
	switch agent {
	case "claude":
		// Write alongside the located native session file so any Claude-specific
		// project directory encoding (e.g. dots, underscores, or resolved symlinks)
		// matches the exact directory Claude CLI resumes from.
		projectDir := filepath.Dir(nativePath)
		newID, err := sessions.WriteClaudeSessionFileInDir(trimmed, projectDir)
		if err != nil {
			return "", "", err
		}
		return newID, newID, nil
	case "codex":
		req, err := agentparams.Resolve("codex", preset.Request(), agentparams.Request{Cwd: cwd, Mode: mode})
		if err != nil {
			return "", "", err
		}
		plan := runtime.CommandPlan{Cwd: trimmed.Workspace, Agent: "codex", Env: store.codexEnv}
		provider, err := drivers.CodexProvider(context.Background(), d.Runner, plan, req)
		if err != nil {
			return "", "", err
		}
		newID, err := sessions.WriteCodexSessionFile(trimmed, store.codexSessionsHome, provider)
		if err != nil {
			return "", "", err
		}
		return newID, newID, nil
	case "agy":
		d.mu.Lock()
		req, err := d.parameterRequest(nativedirs.Cached("agy"))
		dirs := d.launchDirs()
		d.mu.Unlock()
		if err != nil {
			return "", "", err
		}
		ad, err := nativedirs.ResolveAgyLaunch(dirs, req, agentparams.ACP)
		if err != nil {
			return "", "", err
		}
		newID, err := sessions.WriteAgySessionFileWithOptions(trimmed, store.agyAppDataDir, sessions.AgySessionOptions{
			Minimum:    req.Minimum,
			IncludeMCP: len(ad.MCP.Servers) > 0,
		})
		if err != nil {
			return "", "", err
		}
		return newID, newID, nil
	case "pi":
		prepared, _ := sessions.PreparePiTranscript(trimmed, "")
		if prepared.Workspace == "" {
			prepared.Workspace = cwd
		}
		subDir := filepath.Join(d.Home, ".local", "state", "sessionman", "subagents", agentID)
		if err := os.MkdirAll(subDir, 0700); err != nil {
			return "", "", err
		}
		tmpTarget := filepath.Join(subDir, ".session-trimmed-"+randomID()+".jsonl")
		newID, err := sessions.WritePiSessionFileAt(prepared, tmpTarget)
		if err != nil {
			_ = os.Remove(tmpTarget)
			return "", "", err
		}
		newPath := filepath.Join(subDir, "session-"+newID+".jsonl")
		if err := os.Rename(tmpTarget, newPath); err != nil {
			_ = os.Remove(tmpTarget)
			return "", "", err
		}
		return newPath, newID, nil
	default:
		return "", "", fmt.Errorf("unsupported agent %q for trim", agent)
	}
}
