package cli

import "time"

// SetNodeWaitInterval shortens how often nodes create --wait reads the node,
// for tests, and returns a func that puts it back.
func SetNodeWaitInterval(d time.Duration) func() {
	old := nodeWaitInterval
	nodeWaitInterval = d
	return func() { nodeWaitInterval = old }
}

// SetCreateSettle shortens how long and how often nodes create and projects
// create look for what an unconfirmed create made, for tests, and returns a func that puts
// them back.
func SetCreateSettle(timeout, interval time.Duration) func() {
	oldTimeout, oldInterval := createSettleTimeout, createSettleInterval
	createSettleTimeout, createSettleInterval = timeout, interval
	return func() { createSettleTimeout, createSettleInterval = oldTimeout, oldInterval }
}

// DetectAgent exposes detectAgent to the tests.
var DetectAgent = detectAgent

// Interrupted exposes interrupted to the tests.
var Interrupted = interrupted

// InterruptedSearch exposes interruptedSearch to the tests: the moment it
// covers, Ctrl-C between the search's return and its result, is too narrow
// to reach through a command.
var InterruptedSearch = interruptedSearch
