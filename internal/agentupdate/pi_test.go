package agentupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStandaloneReleaseMetadataAndIntegrity(t *testing.T) {
	asset, err := piAssetName()
	if err != nil {
		t.Skip(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("different archive")))
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		var data []byte
		switch r.URL.Path {
		case "/repos/openai/codex/releases/latest":
			url, err := codexReleaseURL("0.173.0")
			if err != nil {
				t.Fatal(err)
			}
			data, _ = json.Marshal(map[string]any{"tag_name": "rust-v0.173.0", "assets": []any{map[string]string{"name": filepath.Base(url), "digest": "sha256:" + sum}}})
		case "/repos/earendil-works/pi/releases/tags/v1.9.1":
			data, _ = json.Marshal(map[string]any{"tag_name": "v1.9.1", "assets": []any{map[string]string{"name": asset, "digest": "sha256:" + sum, "browser_download_url": "https://github.com/archive"}}})
		case "/archive":
			data = []byte("damaged archive")
		default:
			t.Fatalf("unexpected release lookup %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header)}, nil
	})}
	s := (Service{HTTPClient: client}).defaults()
	codex, err := s.latestCodex(context.Background())
	if err != nil || !strings.HasPrefix(codex.URL, "https://github.com/openai/codex/releases/download/rust-v0.173.0/") {
		t.Fatalf("codex=%+v err=%v", codex, err)
	}
	pi, err := s.piRelease(t.Context(), "1.9.1")
	if err != nil || pi.SHA256 != sum {
		t.Fatalf("pi=%+v err=%v", pi, err)
	}
	if _, err = s.stagePi(t.Context(), pi, t.TempDir()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("corrupted release: %v", err)
	}
}
