//go:build !windows

package main

import "os"

func clears(*os.File) bool { return true }
