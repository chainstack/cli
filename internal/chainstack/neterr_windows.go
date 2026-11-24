//go:build windows

package chainstack

import "syscall"

// The errors a refused and a reset connection carry: Winsock's codes. Go's
// syscall.ECONNREFUSED on Windows is a stand-in no connection returns.
var (
	errConnRefused error = syscall.Errno(10061) // WSAECONNREFUSED
	errConnReset   error = syscall.Errno(10054) // WSAECONNRESET
)
