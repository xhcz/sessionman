//go:build !windows

package fslink

import (
	"fmt"
	"os"
	"path/filepath"
)

func IsLink(mode os.FileMode) bool {
	return mode&os.ModeSymlink != 0
}

func sameTarget(existing, target string) bool {
	return existing == target
}

func sameHardlink(link, target string) (bool, error) {
	return false, nil
}

func Create(target, link string) error {
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("create link %s -> %s: %w", link, target, err)
	}
	return nil
}

// Replace atomically points link at target, replacing any existing link.
func Replace(target, link string) error {
	f, err := os.CreateTemp(filepath.Dir(link), ".fslink-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Close()
	_ = os.Remove(tmp)
	defer os.Remove(tmp)
	if err := Create(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return fmt.Errorf("replace link %s -> %s: %w", link, target, err)
	}
	return nil
}
