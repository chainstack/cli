package main

import "os"

// reraise does nothing on Windows, which has no signal to end the process
// by: the exit code says it was interrupted.
func reraise(os.Signal) {}
