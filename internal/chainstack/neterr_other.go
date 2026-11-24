//go:build !windows

package chainstack

import "syscall"

// The errors a refused and a reset connection carry.
var (
	errConnRefused error = syscall.ECONNREFUSED
	errConnReset   error = syscall.ECONNRESET
)
