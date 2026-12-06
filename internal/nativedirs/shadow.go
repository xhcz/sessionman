package nativedirs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const shadowCompleteMarker = ".sessionman-shadow"

// debugOut is swapped by tests to observe build outcomes.
var debugOut io.Writer = os.Stderr

func debugLog(entry map[string]any) {
	if os.Getenv("SM_LOG") != "debug" {
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		fmt.Fprintf(debugOut, "debug log encoding failed: %v\n", err)
		return
	}
	fmt.Fprintln(debugOut, string(data))
}

func shadowRoot() string {
	return filepath.Join(userHome(), ".local", "state", "sessionman", "shadow")
}

// useShadow composes the shadow home at a placeholder of the final depth, so
// relative paths computed against it stay valid once bindShadow names it.
func (ad *AgentDirs) useShadow(agent string) string {
	ad.Shadow = filepath.Join(shadowRoot(), "pending", agent)
	return ad.Shadow
}

type shadowFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type shadowInput struct {
	Agent     string       `json:"agent"`
	ConfigDir string       `json:"configDir"`
	Links     []Symlink    `json:"links"`
	Files     []shadowFile `json:"files"`
	Generated []string     `json:"generated"`
}

// bindShadow names the shadow home after everything Prepare writes into it,
// so identical plans share one home and different plans never collide.
func (ad *AgentDirs) bindShadow(agent, configDir string) error {
	input := shadowInput{Agent: agent, ConfigDir: configDir, Links: append([]Symlink(nil), ad.Symlinks...), Generated: append([]string(nil), ad.Generated...)}
	sort.Slice(input.Links, func(i, j int) bool {
		if input.Links[i].Link != input.Links[j].Link {
			return input.Links[i].Link < input.Links[j].Link
		}
		return input.Links[i].Target < input.Links[j].Target
	})
	for _, patch := range ad.PatchFiles {
		sum := sha256.Sum256(patch.Content)
		input.Files = append(input.Files, shadowFile{patch.Path, hex.EncodeToString(sum[:])})
	}
	sort.Slice(input.Files, func(i, j int) bool { return input.Files[i].Path < input.Files[j].Path })
	sort.Strings(input.Generated)
	data, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode shadow plan: %w", err)
	}
	sum := sha256.Sum256(data)
	ad.shadowHash = hex.EncodeToString(sum[:])
	ad.shadowInput = data

	placeholder := ad.Shadow
	final := filepath.Join(shadowRoot(), ad.shadowHash[:16], agent)
	rebase := func(s string) string { return strings.ReplaceAll(s, placeholder, final) }
	for k, v := range ad.Env {
		ad.Env[k] = rebase(v)
	}
	for i := range ad.Args {
		ad.Args[i] = rebase(ad.Args[i])
	}
	for i := range ad.Symlinks {
		ad.Symlinks[i] = Symlink{rebase(ad.Symlinks[i].Link), rebase(ad.Symlinks[i].Target)}
	}
	for i := range ad.PatchFiles {
		ad.PatchFiles[i] = PatchFile{rebase(ad.PatchFiles[i].Path), bytes.ReplaceAll(ad.PatchFiles[i].Content, []byte(placeholder), []byte(final))}
	}
	for i := range ad.SessionRoots {
		ad.SessionRoots[i] = rebase(ad.SessionRoots[i])
	}
	ad.GenHome, ad.ConfigDir, ad.AppDataDir = rebase(ad.GenHome), rebase(ad.ConfigDir), rebase(ad.AppDataDir)
	ad.Shadow = final
	return nil
}

// prepareShadow lets one launch build a shadow home while concurrent launches
// of the same plan wait and then reuse it; the marker is written last, so a
// home without it is partial and rebuilt.
func prepareShadow(ad *AgentDirs) (err error) {
	entry := map[string]any{"event": "shadow_prepare", "shadow": ad.Shadow, "hash": ad.shadowHash, "input": json.RawMessage(ad.shadowInput)}
	defer func() {
		if err != nil {
			entry["outcome"] = "failed"
			entry["error"] = err.Error()
		}
		debugLog(entry)
	}()
	if err := os.MkdirAll(filepath.Dir(ad.Shadow), 0700); err != nil {
		return fmt.Errorf("create directory %s: %w", filepath.Dir(ad.Shadow), err)
	}
	lockPath := ad.Shadow + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open shadow lock %s: %w", lockPath, err)
	}
	defer lock.Close()
	start := time.Now()
	if err := lockFile(lock); err != nil {
		return fmt.Errorf("lock %s: %w", lockPath, err)
	}
	defer unlockFile(lock)
	entry["lock_wait_ms"] = time.Since(start).Milliseconds()

	marker := filepath.Join(ad.Shadow, shadowCompleteMarker)
	if data, err := os.ReadFile(marker); err == nil && string(data) == ad.shadowHash {
		entry["outcome"] = "reused"
		return ensureCDirs(ad)
	}
	if err := os.RemoveAll(ad.Shadow); err != nil {
		return fmt.Errorf("remove partial shadow %s: %w", ad.Shadow, err)
	}
	if err := prepare(ad); err != nil {
		return err
	}
	if err := os.WriteFile(marker, []byte(ad.shadowHash), 0600); err != nil {
		return fmt.Errorf("write %s: %w", marker, err)
	}
	entry["outcome"] = "rebuilt"
	return nil
}

// ensureCDirs keeps C entries the shadow links into present on reuse; the
// user may delete them while the built home stays valid.
func ensureCDirs(ad *AgentDirs) error {
	for _, dir := range ad.dirs() {
		if err := dirConflict(dir); err != nil {
			return err
		}
	}
	for _, dir := range ad.CDirs {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}
	return nil
}
