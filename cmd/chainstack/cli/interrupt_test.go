package cli_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
	"github.com/chainstack/cli/internal/chainstack"
)

// ctrlC is a transport that cancels the run, as Ctrl-C does, at the first
// request that matches: before sending it, or once its answer has arrived.
type ctrlC struct {
	cancel context.CancelFunc
	match  func(*http.Request) bool
	after  bool // let the request through, then cancel: the API made the change
	mu     sync.Mutex
	done   bool
}

func (c *ctrlC) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	first := !c.done && c.match(req)
	c.done = c.done || first
	c.mu.Unlock()
	if !first {
		return http.DefaultTransport.RoundTrip(req)
	}
	if !c.after {
		c.cancel()
		return nil, req.Context().Err()
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	c.cancel()
	if err == nil && req.Method != http.MethodGet { // the answer never gets read
		_ = resp.Body.Close()
		return nil, context.Canceled
	}
	return resp, err
}

func interruptAt(t *testing.T, h *harness, after bool, match func(*http.Request) bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.ctx = ctx
	h.transport = &ctrlC{cancel: cancel, match: match, after: after}
}

func is(method, path string) func(*http.Request) bool {
	return func(r *http.Request) bool { return r.Method == method && r.URL.Path == path }
}

func TestInterrupt_CreateAfterSending(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	interruptAt(t, h, true, is(http.MethodPost, nodesPath))

	res := h.run(create()...)

	assert.Equal(t, 130, res.code)
	assert.Empty(t, res.out)
	assert.NotContains(t, res.err, "Looking for a node", "no time to look after Ctrl-C")
	errObj := errorOf(t, res.err)
	assert.Equal(t, "interrupted", errObj["code"])
	assert.Equal(t, "unknown", errObj["outcome"], "the API made the node")
	assert.Equal(t, "interrupted after the request was sent, before its answer arrived; the change may or may not have been made",
		errObj["message"])
	assert.Equal(t, "Wait a few minutes, then run `chainstack nodes list --project PR-1 --name eth-ci` to see whether it was "+
		"made, before running this again: the API can take minutes to finish a create.", errObj["hint"],
		"a create can still be waiting in the API: a list read at once could miss it")
}

func TestInterrupt_CreateBeforeSending(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	interruptAt(t, h, false, is(http.MethodPost, nodesPath))

	res := h.run(create()...)

	assert.Equal(t, 130, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "interrupted", errObj["code"])
	assert.Equal(t, "interrupted", errObj["message"])
	assert.Nil(t, errObj["outcome"], "never sent")
}

func TestInterrupt_Wait(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	interruptAt(t, h, true, is(http.MethodGet, nodesPath+"ND-1/"))

	res := h.run(create("--wait")...)

	assert.Equal(t, 130, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "interrupted", errObj["code"])
	assert.Equal(t, "interrupted while waiting: node ND-1 exists, and wasn't running yet", errObj["message"])
	assert.Equal(t, "Run `chainstack nodes get ND-1` to see how it's doing.", errObj["hint"])
	assert.Equal(t, "ND-1", errObj["resource_id"])
}

func TestInterrupt_Read(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	interruptAt(t, h, false, is(http.MethodGet, nodesPath))

	res := h.run("nodes", "list")

	assert.Equal(t, 130, res.code)
	assert.Empty(t, res.out)
	assert.Equal(t, map[string]any{"code": "interrupted", "message": "interrupted"}, errorOf(t, res.err))
}

func TestInterrupt_Prompts(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.ctx = ctx
	h.inTTY, h.errTTY = true, true
	stdin, typing := io.Pipe() // nobody answers
	t.Cleanup(func() { _ = typing.Close() })
	h.in = stdin
	time.AfterFunc(100*time.Millisecond, cancel)

	res := h.run("nodes", "delete", "ND-1")

	assert.Equal(t, 130, res.code, "Ctrl-C at the prompt ends it")
	prompt, errLine, _ := strings.Cut(res.err, "\n")
	assert.Contains(t, prompt, "Delete node ND-1")
	errObj := errorOf(t, errLine)
	assert.Equal(t, "interrupted", errObj["code"])
	assert.Equal(t, "interrupted; nothing was changed", errObj["message"])
	assert.NotContains(t, strings.Join(api.requests, " "), "DELETE")

	t.Run("the key prompt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		h := newHarness(t, api.URL)
		h.ctx, h.inTTY, h.errTTY = ctx, true, true
		blocked := make(chan struct{})
		t.Cleanup(func() { close(blocked) })
		h.secretFn = func() (string, error) { <-blocked; return "", io.EOF }
		time.AfterFunc(100*time.Millisecond, cancel)

		res := h.run("auth", "login", "-o", "json")

		assert.Equal(t, 130, res.code)
		_, errLine, _ := strings.Cut(res.err, "\n") // after the prompt's line
		assert.Equal(t, "interrupted; no key was stored", errorOf(t, errLine)["message"])
		assert.NoFileExists(t, h.configPath())
	})
}

func TestInterrupted_KeepsWhatTheCommandKnew(t *testing.T) {
	accepted := &chainstack.Error{
		Code: "server_error", Message: "the API accepted the change, but its answer couldn't be read",
		Outcome: chainstack.OutcomeUnknown, ResourceID: "ND-1", Exit: chainstack.ExitTransient,
	}
	assert.Same(t, accepted, cli.Interrupted(accepted), "a write that may have been made keeps its message and exit")
	assert.Equal(t, chainstack.ExitTransient, accepted.Exit)

	shown := &chainstack.Error{Code: "write_error", Message: "the project was created as PR-1, but it couldn't be shown", ResourceID: "PR-1", Exit: chainstack.ExitTransient}
	assert.Same(t, shown, cli.Interrupted(shown), "a resource made but not shown keeps its id and its don't-run-again hint")

	marked := &chainstack.Error{Code: chainstack.CodeInterrupted, Message: "interrupted while waiting: node ND-1 exists, and isn't running yet", ResourceID: "ND-1"}
	got := cli.Interrupted(marked)
	assert.Equal(t, marked.Message, got.Message)
	assert.Equal(t, chainstack.ExitInterrupted, got.Exit)

	read := &chainstack.Error{Code: "network_error", Message: "could not reach the API", Exit: chainstack.ExitTransient}
	assert.Equal(t, &chainstack.Error{Code: chainstack.CodeInterrupted, Message: "interrupted", Exit: chainstack.ExitInterrupted},
		cli.Interrupted(read), "a read cut short is just interrupted")
}

func TestInterrupt_KeyFromStdin(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.ctx = ctx
	stdin, typing := io.Pipe() // a pipe whose writer never finishes
	t.Cleanup(func() { _ = typing.Close() })
	h.in = stdin
	time.AfterFunc(100*time.Millisecond, cancel)

	res := h.run("auth", "login", "--api-key-stdin", "--no-verify", "-o", "json")

	assert.Equal(t, 130, res.code)
	assert.Equal(t, "interrupted; no key was stored", errorOf(t, res.err)["message"])
	assert.NoFileExists(t, h.configPath())
}
