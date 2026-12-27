package main

import (
	"os"
	"syscall"
)

// showTyping turns the echo of what is typed off and on; it tells whether that worked.
func showTyping(on bool) bool {
	const echo = 0x0004 // ENABLE_ECHO_INPUT
	var mode uint32
	h := syscall.Handle(os.Stdin.Fd())
	if syscall.GetConsoleMode(h, &mode) != nil {
		return false
	}
	mode &^= echo
	if on {
		mode |= echo
	}
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode").Call(uintptr(h), uintptr(mode))
	return r != 0
}
