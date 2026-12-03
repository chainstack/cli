package chainstack_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

func TestFromAPI_ClassifiesByStatusAndCode(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantCode  string
		wantExit  int
		wantRetry int
		wantHint  string
	}{
		{"400 keeps the API's code", &cloudapi.APIError{Status: 400, Code: "invalid", Message: "bad name"}, "invalid", 1, 0, ""},
		{"401 needs a key", &cloudapi.APIError{Status: 401, Code: "authentication_failed"}, "authentication_failed", 4, 0, ""},
		{"403 quota", &cloudapi.APIError{Status: 403, Code: "quota_exceeded", Message: "over quota"}, "quota_exceeded", 1, 0, ""},
		{"404 without a code", &cloudapi.APIError{Status: 404, Message: "Not found."}, "not_found", 1, 0, ""},
		{"429 with Retry-After", &cloudapi.APIError{Status: 429, Code: "throttled", RetryAfter: 7}, "throttled", 2, 7, "Wait 7 seconds"},
		{"429 with Retry-After 1", &cloudapi.APIError{Status: 429, Code: "throttled", RetryAfter: 1}, "throttled", 2, 1, "Wait 1 second,"},
		{"429 without Retry-After", &cloudapi.APIError{Status: 429}, "throttled", 2, 0, "Wait a minute"},
		{"500 without a code", &cloudapi.APIError{Status: 500}, "server_error", 2, 0, "again shortly"},
		{"network failure", errors.New("dial tcp: connection refused"), "network_error", 2, 0, "network connection"},
		{"timeout", fmt.Errorf("request: %w", context.DeadlineExceeded), "timeout", 2, 0, "again"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// When a client error is classified
			e := chainstack.FromAPI(tc.err)

			// Then it gets the contract's code, exit code and fix
			assert.Equal(t, tc.wantCode, e.Code)
			assert.Equal(t, tc.wantExit, e.Exit)
			assert.Equal(t, tc.wantRetry, e.RetryAfter)
			assert.NotEmpty(t, e.Message)
			assert.Contains(t, e.Hint, tc.wantHint)
		})
	}
}

func TestFromAPI_NonJSONBodyIsClassifiedByStatusAlone(t *testing.T) {
	// Given an HTML page from a gateway, longer than the detail limit
	body := "<html>" + strings.Repeat("x", 1000) + "</html>"

	// When it's classified
	e := chainstack.FromAPI(&cloudapi.APIError{Status: 502, Code: "ignored", Message: body, NonJSON: true})

	// Then the message names the status, not the body, and the body is kept, truncated
	assert.Equal(t, "non-JSON response (HTTP 502)", e.Message)
	assert.Equal(t, "server_error", e.Code)
	assert.Equal(t, chainstack.ExitTransient, e.Exit)
	assert.Less(t, len(e.Detail), len(body))
}

func TestFromAPI_NetworkFailuresInPlainWords(t *testing.T) {
	const api = "http://127.0.0.1:8787/v2/organization/"
	wrap := func(err error) error { return &url.Error{Op: "Get", URL: api, Err: err} }
	cases := []struct {
		name, want, hint string
		err              error
	}{
		{
			"nothing listening", "could not reach http://127.0.0.1:8787: nothing accepted the connection", "that URL",
			wrap(&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", chainstack.ErrConnRefused)}),
		},
		{
			"no such host", "could not reach http://127.0.0.1:8787: its host name didn't resolve", "that URL",
			wrap(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}}),
		},
		{
			"cut off mid-answer", "the connection to the Chainstack API closed before its answer was complete", "network connection",
			fmt.Errorf("cloud: read response %s: %w", api, io.ErrUnexpectedEOF),
		},
		{
			"anything else", "could not reach http://127.0.0.1:8787", "network connection",
			wrap(errors.New("tls: handshake failure")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// When a network failure is classified
			e := chainstack.FromAPI(tc.err)

			// Then the message says what happened without Go's error chain, which --verbose keeps
			assert.Equal(t, tc.want, e.Message)
			assert.NotContains(t, e.Message, "cloud:")
			assert.Contains(t, e.Hint, tc.hint)
			assert.Equal(t, tc.err.Error(), e.Detail)
			assert.Equal(t, "network_error", e.Code)
			assert.Equal(t, chainstack.ExitTransient, e.Exit)
		})
	}
}

func TestFromAPI_RedirectsSayWhereToAndWhatToCheck(t *testing.T) {
	t.Run("a read redirected to another host", func(t *testing.T) {
		// Given the client refused to follow a redirect, wrapped as http.Client wraps it
		err := fmt.Errorf("cloud: request https://api.example.test/v2/projects/: %w",
			&cloudapi.RedirectError{To: "https://elsewhere.example.test"})

		// When it's classified
		e := chainstack.FromAPI(err)

		// Then it says where it led and that the key stayed, not "could not reach"
		assert.Equal(t, "the API URL redirected to https://elsewhere.example.test, which chainstack doesn't follow, "+
			"so the API key isn't sent there", e.Message)
		assert.Contains(t, e.Hint, "CHAINSTACK_API_URL")
		assert.NotContains(t, e.Hint, "network connection")
		assert.Equal(t, chainstack.ExitTransient, e.Exit, "the exit code stays a network failure's")
		assert.Contains(t, e.Detail, "refusing cross-origin redirect", "the raw error shows with --verbose")
	})
	t.Run("a write answered with a redirect", func(t *testing.T) {
		// When a write's 3xx answer, with no body, is classified
		e := chainstack.FromAPI(&cloudapi.APIError{
			Status: 307, NoEnvelope: true, NonJSON: true,
			Location: "http://elsewhere.example.test/v2/projects/",
		})

		// Then it names the redirect and says the change wasn't made
		assert.Equal(t, "the API answered HTTP 307, a redirect to http://elsewhere.example.test, "+
			"which chainstack doesn't follow for a change", e.Message)
		assert.Contains(t, e.Hint, "CHAINSTACK_API_URL")
		assert.Equal(t, chainstack.ExitInvalid, e.Exit)
	})
}

func TestFromAPI_JSONWithoutTheEnvelopeNeverBecomesTheMessage(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantMessage string
	}{
		{"a detail string becomes the message", `{"detail":"Not found."}`, "Not found."},
		{"no detail falls back to the status", `{"errors":["x"]}`, "not found in your organization"},
		{"a non-string detail falls back too", `{"detail":{"x":1}}`, "not found in your organization"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := chainstack.FromAPI(&cloudapi.APIError{Status: 404, Message: tc.body, NoEnvelope: true})

			assert.Equal(t, tc.wantMessage, e.Message)
			assert.Equal(t, "not_found", e.Code)
			assert.Equal(t, tc.body, e.Detail, "the body stays for --verbose")
		})
	}
}

func TestAsError(t *testing.T) {
	// Given an error the CLI didn't classify, and one it did
	plain := errors.New(`unknown command "nope"`)
	typed := chainstack.NotLoggedIn()

	// Then the first is the caller's to fix, and the second passes through
	assert.Equal(t, chainstack.ExitInvalid, chainstack.AsError(plain).Exit)
	assert.Equal(t, chainstack.CodeInvalid, chainstack.AsError(plain).Code)
	assert.Same(t, typed, chainstack.AsError(fmt.Errorf("wrapped: %w", typed)))
	assert.Equal(t, chainstack.ExitAuth, typed.Exit)
}

func TestFromAPI_AnUnreadableResponseIsNotANetworkError(t *testing.T) {
	for name, cause := range map[string]error{
		"malformed":     &json.SyntaxError{},
		"cut short":     io.ErrUnexpectedEOF,
		"another shape": &json.UnmarshalTypeError{},
	} {
		e := chainstack.FromAPI(&cloudapi.DecodeError{Err: cause})
		assert.Equal(t, chainstack.CodeServerError, e.Code, name)
		assert.Equal(t, chainstack.ExitTransient, e.Exit, name)
		assert.Equal(t, "the Chainstack API sent a response the CLI can't read", e.Message, name)
	}

	// A connection cut before the response arrived is still a network failure.
	e := chainstack.FromAPI(fmt.Errorf("cloud: request https://api.example.test/v2/projects/: %w", io.ErrUnexpectedEOF))
	assert.Equal(t, chainstack.CodeNetworkError, e.Code)

	// So is one cut while the body arrives, and a timeout then is a timeout.
	e = chainstack.FromAPI(fmt.Errorf("cloud: read response https://api.example.test/v2/projects/: %w", io.ErrUnexpectedEOF))
	assert.Equal(t, chainstack.CodeNetworkError, e.Code)
	e = chainstack.FromAPI(fmt.Errorf("cloud: read response https://api.example.test/v2/projects/: %w", context.DeadlineExceeded))
	assert.Equal(t, chainstack.CodeTimeout, e.Code)
}

func TestFromAPI_AResponseTooLargeIsItsOwnCode(t *testing.T) {
	e := chainstack.FromAPI(fmt.Errorf("get: %w", &cloudapi.ResponseTooLargeError{Limit: cloudapi.MaxResponseBytes}))
	assert.Equal(t, "response_too_large", e.Code)
	assert.Equal(t, "the Chainstack API's response was larger than 64 MiB, so chainstack stopped reading it", e.Message)
	assert.Equal(t, chainstack.ExitTransient, e.Exit)
}
