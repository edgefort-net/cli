package main

import (
	"os"
	"syscall"
)

// clears tells whether this console understands the code that clears a line; it switches that on where it can.
func clears(f *os.File) bool {
	const vt = 0x0004 // ENABLE_VIRTUAL_TERMINAL_PROCESSING
	var mode uint32
	h := syscall.Handle(f.Fd())
	if syscall.GetConsoleMode(h, &mode) != nil {
		return false
	}
	if mode&vt != 0 {
		return true
	}
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode").Call(uintptr(h), uintptr(mode|vt))
	return r != 0
}
