package subagents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xhcz/sessionman/internal/runtime"
)

const IsolationWorktree = "worktree"

// Worktree is the git worktree an ExternalSubagent runs in for its whole lifetime. SessionMan never
// removes it, because continuation reuses it and its uncommitted work belongs to the user.
type Worktree struct {
	Repo, Path, Branch, Base, Original string
	Remaining                          string
}

// worktreeMu serializes worktree creation: concurrent "git worktree add" in one repository reads
// another worktree's half-written metadata and fails (observed with git 2.39).
var worktreeMu sync.Mutex

func WorktreeDir(home, id string) string {
	return filepath.Join(home, ".local", "state", "sessionman", "worktrees", id)
}

func gitRun(ctx context.Context, runner runtime.Runner, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	plan := runtime.CommandPlan{Executable: "git", Args: append([]string{"-C", dir}, args...)}
	result, err := runner.Execute(ctx, plan, runtime.ExecuteOptions{CancelProcessGroup: true})
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("git %s: %w; stderr: %s", strings.Join(args, " "), err, strings.TrimSpace(result.Stderr))
	}
	return strings.TrimSpace(result.Stdout), nil
}

func (s *Server) git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitRun(ctx, s.Runner, dir, args...)
}

func within(base, path string) (string, bool) {
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// createWorktree adds a new worktree at HEAD of the repository containing cwd and returns it with
// the agent working directory inside it. A rejected call leaves no worktree behind. It ignores the
// connection context so a connection ending mid-call cannot interrupt git half way.
func (s *Server) createWorktree(id, cwd string) (*Worktree, string, error) {
	ctx := context.Background()
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	realCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, "", err
	}
	top, err := s.git(ctx, realCwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, "", fmt.Errorf("isolation %q requires the working directory %s to be inside a git work tree; no task started: %w", IsolationWorktree, cwd, err)
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return nil, "", err
	}
	base, err := s.git(ctx, top, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, "", fmt.Errorf("isolation %q requires a commit at HEAD of %s to base the worktree on; no task started: %w", IsolationWorktree, top, err)
	}
	rel, inside := within(top, realCwd)
	if !inside {
		return nil, "", fmt.Errorf("working directory %s is not inside repository %s; no task started", cwd, top)
	}
	parent := filepath.Dir(WorktreeDir(s.Home, id))
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, "", err
	}
	if parent, err = filepath.EvalSymlinks(parent); err != nil {
		return nil, "", err
	}
	path := filepath.Join(parent, id)
	if _, inside := within(top, path); inside {
		return nil, "", fmt.Errorf("worktree location %s is inside repository %s; no task started", path, top)
	}
	w := &Worktree{Repo: top, Path: path, Branch: "sessionman/" + id, Base: base, Original: realCwd}
	if _, err := s.git(ctx, top, "worktree", "add", "-b", w.Branch, path, base); err != nil {
		return nil, "", fmt.Errorf("creating worktree %s failed; no task started: %w", path, err)
	}
	reject := func(err error) (*Worktree, string, error) {
		if _, cleanupErr := s.git(context.Background(), top, "worktree", "remove", path); cleanupErr != nil {
			return nil, "", fmt.Errorf("%w; the new worktree %s could not be removed: %v", err, path, cleanupErr)
		}
		if _, cleanupErr := s.git(context.Background(), top, "branch", "-D", w.Branch); cleanupErr != nil {
			return nil, "", fmt.Errorf("%w; branch %s could not be removed: %v", err, w.Branch, cleanupErr)
		}
		return nil, "", err
	}
	agentCwd := filepath.Join(w.Path, rel)
	if info, err := os.Stat(agentCwd); err != nil || !info.IsDir() {
		return reject(fmt.Errorf("working directory %s is not tracked at HEAD %s, so it does not exist in the worktree; no task started", cwd, base))
	}
	return w, agentCwd, nil
}

func checkWorktree(a *ExternalSubagentState) error {
	if a.Worktree == nil {
		return nil
	}
	if info, err := os.Stat(a.Cwd); err != nil || !info.IsDir() {
		return fmt.Errorf("isolation worktree directory %s unavailable; no replacement created and nothing runs in the original directory", a.Cwd)
	}
	return nil
}

func worktreeRemaining(runner runtime.Runner, w *Worktree) string {
	if _, err := os.Stat(w.Path); err != nil {
		return "worktree directory missing: " + err.Error()
	}
	// Keep the whole snapshot within the daemon's stop wait.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	status, err := gitRun(ctx, runner, w.Path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "unknown: " + err.Error()
	}
	head, err := gitRun(ctx, runner, w.Path, "rev-parse", "HEAD")
	if err != nil {
		return "unknown: " + err.Error()
	}
	text := "HEAD unchanged at base"
	if head != w.Base {
		text = "HEAD moved to " + head
	}
	if status == "" {
		return text + "; no uncommitted changes"
	}
	lines := strings.Split(status, "\n")
	if len(lines) > 50 {
		lines = append(lines[:50], fmt.Sprintf("... %d more", len(lines)-50))
	}
	return text + "; uncommitted changes (git status --porcelain):\n" + strings.Join(lines, "\n")
}

func (w *Worktree) describe(agentCwd string) string {
	text := fmt.Sprintf("Isolation: worktree path=%q branch=%s base=%s repository=%q; agent cwd=%q. The original working directory %q is not modified; its uncommitted changes are not copied into the worktree.\n", w.Path, w.Branch, w.Base, w.Repo, agentCwd, w.Original)
	remaining := w.Remaining
	if remaining == "" {
		remaining = "not recorded yet"
	}
	return text + fmt.Sprintf("Worktree retention: kept after completion, failure and cancellation; SessionMan never removes it. State after last task: %s\nRemove when done: git -C %q worktree remove %q (add --force to discard its changes) && git -C %q branch -D %s\n", remaining, w.Repo, w.Path, w.Repo, w.Branch)
}

func IsolationLimits() string {
	return "Isolation: worktree creates a new git worktree at ~/.local/state/sessionman/worktrees/<id>; the worktree is kept after completion. "
}
