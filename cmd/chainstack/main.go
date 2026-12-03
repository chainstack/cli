// Command chainstack is the command-line interface for the Chainstack
// Platform.
package main

import (
	"context"
	"io"
	"log"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/chainstack/cli/cmd/chainstack/cli"
	"github.com/chainstack/cli/internal/chainstack"
)

func main() {
	// net/http logs some protocol errors through the standard logger, with
	// bytes the server sent, around the CLI's own output and its redaction of
	// the API key. chainstack logs nothing itself, so nothing is lost.
	log.SetOutput(io.Discard)

	// The first Ctrl-C (or SIGTERM, as a CI system sends to cancel a job)
	// cancels the run, so the command can say what it knows; a second one
	// ends the process at once. A signal the process started with ignored,
	// as a background job's Ctrl-C is, stays ignored.
	ctx, cancel := context.WithCancel(context.Background())
	var catch []os.Signal
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		if !signal.Ignored(s) {
			catch = append(catch, s)
		}
	}
	var caught atomic.Value
	if len(catch) > 0 {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, catch...)
		go func() {
			s := <-signals
			caught.Store(s)
			signal.Reset(catch...)
			cancel()
		}()
	}

	code := cli.RunContext(ctx, os.Args[1:], cli.ProcessIO())
	if s, ok := caught.Load().(os.Signal); ok && code == chainstack.ExitInterrupted {
		// End by the signal, as an uncaught one would, so a calling shell
		// script stops too rather than run its next command. A run that
		// finished, or failed for its own reason, keeps its exit code.
		reraise(s)
	}
	os.Exit(code)
}
