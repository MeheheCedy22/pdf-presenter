//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detach puts the browser in its own session, so Ctrl+C in our terminal doesn't also kill a browser we started.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
