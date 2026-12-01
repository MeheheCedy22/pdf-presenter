//go:build !windows

package main

import (
	"os/exec"
	"syscall"
	"testing"
)

// A browser we launch must not share our process group, or Ctrl+C in the terminal would kill it too.
func TestDetachNewSession(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if pgid != cmd.Process.Pid || pgid == syscall.Getpgrp() {
		t.Errorf("child pgid %d, child pid %d, our pgid %d", pgid, cmd.Process.Pid, syscall.Getpgrp())
	}
}
