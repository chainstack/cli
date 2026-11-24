//go:build !windows

package main

import (
	"os"
	"syscall"
	"time"
)

// reraise ends the process by s, its default action restored.
func reraise(s os.Signal) {
	if sig, ok := s.(syscall.Signal); ok {
		if syscall.Kill(syscall.Getpid(), sig) == nil {
			time.Sleep(time.Second) // it arrives at once; this is only in case it doesn't
		}
	}
}
