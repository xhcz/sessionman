// Package fslink creates and inspects the filesystem links SessionMan uses to
// project one path onto another. On Unix these are symbolic links; on Windows
// they are directory junctions and file hardlinks, which need no elevation.
package fslink

import (
	"errors"
	"fmt"
	"os"
)

type Kind int

const (
	Missing Kind = iota
	// Real is a file or directory that is not a link.
	Real
	Link
)

// State describes what exists at a link path. Target is set for Kind Link.
// A Windows file hardlink is indistinguishable from its target and reports
// Real; use PointsTo to compare it.
type State struct {
	Kind   Kind
	Target string
}

// ErrTargetMissing reports that the platform cannot link to a target that does
// not exist yet (Windows must know whether it is a file or a directory).
var ErrTargetMissing = errors.New("link target does not exist")

// Targets reports whether s is a link whose target equals target.
func (s State) Targets(target string) bool {
	return s.Kind == Link && sameTarget(s.Target, target)
}

func Inspect(link string) (State, error) {
	info, err := os.Lstat(link)
	if errors.Is(err, os.ErrNotExist) {
		return State{Kind: Missing}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("inspect link %s: %w", link, err)
	}
	if !IsLink(info.Mode()) {
		return State{Kind: Real}, nil
	}
	target, err := os.Readlink(link)
	if err != nil {
		return State{}, fmt.Errorf("read link %s: %w", link, err)
	}
	return State{Kind: Link, Target: target}, nil
}

// PointsTo reports whether link projects target, including Windows file
// hardlinks that Inspect cannot tell apart from real files.
func PointsTo(link, target string) (bool, error) {
	state, err := Inspect(link)
	if err != nil {
		return false, err
	}
	switch state.Kind {
	case Link:
		return state.Targets(target), nil
	case Real:
		return sameHardlink(link, target)
	}
	return false, nil
}
