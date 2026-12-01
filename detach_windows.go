package main

import "os/exec"

// detach is a no-op: Ctrl+C in a Windows console isn't delivered to separately started GUI processes.
func detach(cmd *exec.Cmd) {}
