//go:build !windows

package main

import (
	"os"
	"os/exec"
)

// showTyping turns the echo of what is typed off and on; it tells whether that worked.
func showTyping(on bool) bool {
	how := "-echo"
	if on {
		how = "echo"
	}
	cmd := exec.Command("stty", how)
	cmd.Stdin = os.Stdin
	return cmd.Run() == nil
}
