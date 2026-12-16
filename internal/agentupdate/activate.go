package agentupdate

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/xhcz/sessionman/internal/clibin"
	"github.com/xhcz/sessionman/internal/fslink"
)

// activate points the agent's managed active directory at a committed version.
func activate(root, agent, version string) (func() error, error) {
	active := clibin.ActiveDir(root, agent)
	if err := os.MkdirAll(filepath.Dir(active), 0700); err != nil {
		return nil, err
	}
	state, err := fslink.Inspect(active)
	if err != nil {
		return nil, err
	}
	if state.Kind == fslink.Real {
		return nil, fmt.Errorf("managed CLI path %s is not a link", active)
	}
	if err := fslink.Replace(version, active); err != nil {
		// Windows removes the previous junction before creating its replacement.
		if state.Kind == fslink.Link {
			if _, statErr := os.Lstat(active); os.IsNotExist(statErr) {
				if restoreErr := fslink.Create(state.Target, active); restoreErr != nil {
					return nil, fmt.Errorf("activate: %w; restore prior selection: %v", err, restoreErr)
				}
			}
		}
		return nil, err
	}
	return func() error {
		if state.Kind == fslink.Missing {
			return os.Remove(active)
		}
		return fslink.Replace(state.Target, active)
	}, nil
}
