package agentupdate

import (
	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/fslink"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedWindowsActivationPreservesSelection(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "previous version")
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := activate(root, "pi", old); err != nil {
		t.Fatal(err)
	}
	if _, err := activate(root, "pi", filepath.Join(root, "missing")); err == nil {
		t.Fatal("accepted missing version directory")
	}
	ok, err := fslink.PointsTo(clibin.ActiveDir(root, "pi"), old)
	if err != nil || !ok {
		t.Fatalf("lost prior selection: %v", err)
	}
}
