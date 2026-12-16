//go:build !windows

package clibin

import "os/exec"

func Background(cmd *exec.Cmd) {}
