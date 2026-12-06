package nativedirs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func outcomes(t *testing.T, log string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	scanner := bufio.NewScanner(strings.NewReader(log))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var entry struct {
			Event   string `json:"event"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry.Event != "shadow_prepare" {
			continue
		}
		counts[entry.Outcome]++
	}
	return counts
}

// shadowFixture lays out a home whose pi C composes generated skills from
// the agent, unified and shared skill roots.
func shadowFixture(t *testing.T) (home, configDir string) {
	t.Helper()
	tmp := t.TempDir()
	home = filepath.Join(tmp, "home")
	configDir = filepath.Join(tmp, "config")
	native := filepath.Join(home, ".pi", "agent")
	for _, dir := range []string{
		native,
		filepath.Join(configDir, "pi", "skills", "own-skill"),
		filepath.Join(configDir, "skills", "alma-send-file"),
		filepath.Join(home, ".agents", "skills", "shared-skill"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"auth.json", "models.json"} {
		if err := os.WriteFile(filepath.Join(native, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv(nativePrefix+"PI_CODING_AGENT_DIR", "")
	t.Setenv("SM_AGENTS_DIR", "")
	t.Setenv("SM_LOG", "debug")
	return home, configDir
}

func captureDebug(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	previous := debugOut
	debugOut = buf
	t.Cleanup(func() { debugOut = previous })
	return buf
}

func assertSkillLinks(t *testing.T, home, configDir, shadow string) {
	t.Helper()
	want := map[string]string{
		"own-skill":      filepath.Join(configDir, "pi", "skills", "own-skill"),
		"alma-send-file": filepath.Join(configDir, "skills", "alma-send-file"),
		"shared-skill":   filepath.Join(home, ".agents", "skills", "shared-skill"),
	}
	entries, err := os.ReadDir(filepath.Join(shadow, "skills"))
	if err != nil {
		t.Fatalf("read shadow skills: %v", err)
	}
	if len(entries) != len(want) {
		t.Fatalf("shadow skills has %d entries, want %d", len(entries), len(want))
	}
	for name, target := range want {
		got, err := os.Readlink(filepath.Join(shadow, "skills", name))
		if err != nil {
			t.Fatalf("readlink %s: %v", name, err)
		}
		if got != target {
			t.Fatalf("%s -> %q, want %q", name, got, target)
		}
	}
	if data, err := os.ReadFile(filepath.Join(shadow, shadowCompleteMarker)); err != nil || len(data) != 64 {
		t.Fatalf("completion marker = %q, %v", data, err)
	}
}

func resolvePrepare(configDir string) (*AgentDirs, error) {
	ad, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		return nil, err
	}
	return ad, Prepare(ad)
}

func TestPrepareShadowConcurrentSingleBuild(t *testing.T) {
	home, configDir := shadowFixture(t)
	log := captureDebug(t)

	const n = 16
	var wg sync.WaitGroup
	shadows := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ad, err := resolvePrepare(configDir)
			errs[i] = err
			if ad != nil {
				shadows[i] = ad.Shadow
			}
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("launch %d: %v", i, err)
		}
		if shadows[i] != shadows[0] {
			t.Fatalf("launch %d shadow %q, want %q", i, shadows[i], shadows[0])
		}
	}
	if got := outcomes(t, log.String()); got["rebuilt"] != 1 || got["reused"] != n-1 || got["failed"] != 0 {
		t.Fatalf("outcomes = %v, want 1 rebuilt and %d reused\n%s", got, n-1, log.String())
	}
	assertSkillLinks(t, home, configDir, shadows[0])
}

func TestShadowPrepareHelperProcess(t *testing.T) {
	configDir := os.Getenv("SM_SHADOW_HELPER_CONFIG")
	if configDir == "" {
		t.Skip("helper process for TestPrepareShadowMultiProcessSingleBuild")
	}
	if _, err := resolvePrepare(configDir); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareShadowMultiProcessSingleBuild(t *testing.T) {
	home, configDir := shadowFixture(t)

	const n = 8
	cmds := make([]*exec.Cmd, n)
	stderr := make([]*bytes.Buffer, n)
	for i := range n {
		cmd := exec.Command(os.Args[0], "-test.run=^TestShadowPrepareHelperProcess$")
		cmd.Env = append(os.Environ(), "SM_SHADOW_HELPER_CONFIG="+configDir)
		stderr[i] = &bytes.Buffer{}
		cmd.Stderr = stderr[i]
		cmd.Stdout = stderr[i]
		cmds[i] = cmd
	}
	for _, cmd := range cmds {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	var all strings.Builder
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v\n%s", i, err, stderr[i])
		}
		all.WriteString(stderr[i].String())
	}
	if got := outcomes(t, all.String()); got["rebuilt"] != 1 || got["reused"] != n-1 || got["failed"] != 0 {
		t.Fatalf("outcomes = %v, want 1 rebuilt and %d reused\n%s", got, n-1, all.String())
	}
	ad, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	assertSkillLinks(t, home, configDir, ad.Shadow)
}

func TestShadowDirFollowsPlan(t *testing.T) {
	home, configDir := shadowFixture(t)
	first, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	again, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	if first.Shadow != again.Shadow {
		t.Fatalf("identical plan got %q and %q", first.Shadow, again.Shadow)
	}

	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills", "new-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	changed, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	if changed.Shadow == first.Shadow {
		t.Fatalf("changed skills reused shadow %q", first.Shadow)
	}

	other := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(filepath.Join(other, "skills", "alma-send-file"), 0o755); err != nil {
		t.Fatal(err)
	}
	elsewhere, err := Resolve("pi", Dirs{ConfigDir: other})
	if err != nil {
		t.Fatal(err)
	}
	if elsewhere.Shadow == changed.Shadow {
		t.Fatalf("different C reused shadow %q", changed.Shadow)
	}
	for _, ad := range []*AgentDirs{first, changed, elsewhere} {
		if !strings.HasPrefix(ad.Env["PI_CODING_AGENT_DIR"], ad.Shadow) || strings.Contains(ad.Shadow, "pending") {
			t.Fatalf("plan not rebased onto %q: %v", ad.Shadow, ad.Env)
		}
		for _, link := range ad.Symlinks {
			if strings.Contains(link.Link, string(filepath.Separator)+"pending"+string(filepath.Separator)) {
				t.Fatalf("link %q still under placeholder", link.Link)
			}
		}
	}
}

func TestPrepareShadowRecoversFailedBuild(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	home, configDir := shadowFixture(t)
	log := captureDebug(t)
	ad, err := Resolve("pi", Dirs{ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}

	// A crashed builder leaves a partial home without the completion marker.
	if err := os.MkdirAll(filepath.Join(ad.Shadow, "skills", "half-written"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Read-only C/pi makes the build fail after the shadow home exists.
	cPi := filepath.Join(configDir, "pi")
	if err := os.Chmod(cPi, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(ad); err == nil {
		t.Fatal("Prepare succeeded on read-only C")
	}
	if _, err := os.Stat(filepath.Join(ad.Shadow, shadowCompleteMarker)); !os.IsNotExist(err) {
		t.Fatalf("failed build left a completion marker: %v", err)
	}
	if err := os.Chmod(cPi, 0o755); err != nil {
		t.Fatal(err)
	}

	again, err := resolvePrepare(configDir)
	if err != nil {
		t.Fatalf("Prepare after failure: %v", err)
	}
	if got := outcomes(t, log.String()); got["failed"] != 1 || got["rebuilt"] != 1 {
		t.Fatalf("outcomes = %v, want 1 failed then 1 rebuilt\n%s", got, log.String())
	}
	assertSkillLinks(t, home, configDir, again.Shadow)
}

func TestPrepareShadowReuseRecreatesCDirs(t *testing.T) {
	_, configDir := shadowFixture(t)
	log := captureDebug(t)
	if _, err := resolvePrepare(configDir); err != nil {
		t.Fatal(err)
	}
	prompts := filepath.Join(configDir, "pi", "prompts")
	if err := os.RemoveAll(prompts); err != nil {
		t.Fatal(err)
	}
	ad, err := resolvePrepare(configDir)
	if err != nil {
		t.Fatalf("reuse: %v", err)
	}
	if got := outcomes(t, log.String()); got["rebuilt"] != 1 || got["reused"] != 1 {
		t.Fatalf("outcomes = %v, want 1 rebuilt then 1 reused\n%s", got, log.String())
	}
	if info, err := os.Stat(prompts); err != nil || !info.IsDir() {
		t.Fatalf("C dir %s not recreated on reuse: %v", prompts, err)
	}
	if target, err := os.Readlink(filepath.Join(ad.Shadow, "prompts")); err != nil || target != prompts {
		t.Fatalf("prompts link = %q, %v; want %q", target, err, prompts)
	}

	// A C entry turned into a file is a conflict even when the home is reused.
	if err := os.RemoveAll(prompts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prompts, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolvePrepare(configDir); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("reuse over conflicting C entry: err = %v, want not a directory", err)
	}
}
