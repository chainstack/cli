package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

const (
	goodKey   = "abc123.s3cr3t-part"
	secretBit = "s3cr3t-part"
)

// fakeAPI serves GET /v2/organization/ for goodKey and rejects other keys.
type fakeAPI struct {
	*httptest.Server
	agents   []string
	mu       sync.Mutex
	requests int
}

func newFakeAPI(t *testing.T, handler http.HandlerFunc) *fakeAPI {
	t.Helper()
	api := &fakeAPI{}
	if handler != nil {
		handler = withOrganization(handler)
	}
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("Authorization") != "Bearer "+goodKey:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"authentication_failed","message":"Invalid API key."}}`))
			case r.URL.Path == "/v2/organization/":
				_, _ = w.Write([]byte(`{"id":"RG-123456","name":"Acme","extra":"kept"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.requests++
		api.agents = append(api.agents, r.Header.Get("User-Agent"))
		api.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(api.Close)
	return api
}

// withOrganization lets a test's own fake API leave GET /v2/organization/
// out: a dry run reads it to name the organization, and a handler that
// answers 404 there gets a default organization instead. A handler that
// serves the organization keeps its answer.
func withOrganization(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != organizationPath {
			handler(w, r)
			return
		}
		rec := httptest.NewRecorder()
		handler(rec, r)
		if rec.Code == http.StatusNotFound {
			_, _ = w.Write([]byte(`{"id":"RG-123456","name":"Acme"}`))
			return
		}
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// harness runs chainstack in-process with its own environment and config dir.
type harness struct {
	t         *testing.T
	env       map[string]string
	transport http.RoundTripper
	stdin     string
	secret    string
	inTTY     bool
	outTTY    bool
	errTTY    bool
	failOut   bool                   // stdout fails every write, as a full disk or a closed pipe does
	ctx       context.Context        // nil: Run; otherwise RunContext with it
	in        io.Reader              // stdin, instead of stdin's text
	secretFn  func() (string, error) // the key prompt's read, instead of secret
}

type result struct {
	out  string
	err  string
	code int
}

func newHarness(t *testing.T, apiURL string) *harness {
	t.Helper()
	return &harness{t: t, env: map[string]string{
		"XDG_CONFIG_HOME":    t.TempDir(),
		"CHAINSTACK_API_URL": apiURL,
	}}
}

func (h *harness) io(out, errOut *bytes.Buffer) cli.IO {
	var stdout io.Writer = out
	if h.failOut {
		stdout = failingWriter{}
	}
	var in io.Reader = strings.NewReader(h.stdin)
	if h.in != nil {
		in = h.in
	}
	readSecret := func() (string, error) { return h.secret, nil }
	if h.secretFn != nil {
		readSecret = h.secretFn
	}
	return cli.IO{
		In:         in,
		Out:        stdout,
		Err:        errOut,
		Getenv:     func(key string) string { return h.env[key] },
		ReadSecret: readSecret,
		Transport:  h.transport,
		InTTY:      h.inTTY,
		OutTTY:     h.outTTY,
		ErrTTY:     h.errTTY,
	}
}

func (h *harness) run(args ...string) result {
	h.t.Helper()
	var out, errOut bytes.Buffer
	var code int
	if h.ctx != nil {
		code = cli.RunContext(h.ctx, args, h.io(&out, &errOut))
	} else {
		code = cli.Run(args, h.io(&out, &errOut))
	}
	return result{out: out.String(), err: errOut.String(), code: code}
}

func (h *harness) configPath() string {
	return filepath.Join(h.env["XDG_CONFIG_HOME"], "chainstack", "config.yaml")
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(s), &m), s)
	return m
}

// errorOf finds the JSON error among stderr's JSON lines and returns its
// "error" object.
func errorOf(t *testing.T, stderr string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if errObj, ok := decode(t, line)["error"].(map[string]any); ok {
			return errObj
		}
	}
	require.Fail(t, "no error line on stderr", stderr)
	return nil
}

func TestHelp_EveryCommandMeetsTheBar(t *testing.T) {
	// Agents read --help before acting: every command needs a Short, a Long and
	// a runnable Example, and every flag its values and default.
	root := cli.NewRootCmd(cli.IO{Getenv: func(string) string { return "" }})
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := cmd.CommandPath()
		assert.NotEmpty(t, cmd.Short, "%s: Short", path)
		assert.NotEmpty(t, cmd.Long, "%s: Long", path)
		assert.Contains(t, cmd.Example, "chainstack", "%s: Example", path)
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			assert.Contains(t, f.Usage, "default", "%s --%s: usage must state the default", path, f.Name)
		})
		// The usage states the default; cobra's own "(default …)" would repeat it.
		assert.NotContains(t, cmd.LocalFlags().FlagUsages(), "(default ", "%s: a default shows twice", path)
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
}

func TestRoot_BareCommandPrintsHelp(t *testing.T) {
	res := newHarness(t, "").run()

	assert.Equal(t, 0, res.code)
	assert.Contains(t, res.out, "auth")
	assert.Contains(t, res.out, "Exit codes")
}

func TestRoot_UsageErrorsExitOne(t *testing.T) {
	h := newHarness(t, "")
	for _, args := range [][]string{{"nope"}, {"auth", "nope"}, {"version", "--bogus"}, {"version", "extra"}, {"-o", "xml", "version"}} {
		res := h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.Empty(t, res.out, args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "invalid", errObj["code"], args)
		assert.NotEmpty(t, errObj["hint"], args)
	}
}

func TestLogin_StoresAVerifiedKey(t *testing.T) {
	// Given a key piped in
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	h.stdin = goodKey + "\n"

	// When logging in
	res := h.run("auth", "login", "--api-key-stdin")

	// Then the result is auth status's, and the key is stored privately
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "chainstack/v1", got["schema"])
	assert.Equal(t, map[string]any{"id": "RG-123456", "name": "Acme", "extra": "kept"}, got["organization"])
	assert.Equal(t, api.URL, got["api_url"])
	assert.Equal(t, "abc123", got["key_prefix"])
	assert.Equal(t, "file", got["key_source"])
	assert.NotContains(t, res.out+res.err, secretBit)

	info, err := os.Stat(h.configPath())
	require.NoError(t, err)
	if runtime.GOOS != "windows" { // no Unix permission bits there
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	assert.True(t, strings.HasPrefix(api.agents[0], "chainstack/"), api.agents[0])
}

func TestLogin_RejectedKeyIsNotStored(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	h.stdin = "wrong.key"

	res := h.run("auth", "login", "--api-key-stdin")

	assert.Equal(t, 4, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "authentication_failed", errObj["code"])
	assert.Contains(t, errObj["message"], "wasn't stored")
	assert.NoFileExists(t, h.configPath())
}

func TestLogin_KeySources(t *testing.T) {
	api := newFakeAPI(t, nil)

	t.Run("no key outside a terminal exits 1 naming the fix", func(t *testing.T) {
		res := newHarness(t, api.URL).run("auth", "login")
		assert.Equal(t, 1, res.code)
		assert.Contains(t, res.err, "--api-key-stdin")
		assert.Contains(t, res.err, "CHAINSTACK_API_KEY")
	})

	t.Run("--api-key-stdin is refused on a terminal", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.inTTY = true
		res := h.run("auth", "login", "--api-key-stdin")
		assert.Equal(t, 1, res.code)
		assert.Contains(t, res.err, "stdin is a terminal")
	})

	t.Run("a terminal gets a prompt", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.inTTY, h.errTTY, h.secret = true, true, goodKey
		res := h.run("auth", "login")
		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, "Chainstack API key:")
	})

	t.Run("no prompt when stderr is redirected", func(t *testing.T) {
		// A program may be reading stderr as JSON lines, so nothing but JSON goes there
		h := newHarness(t, api.URL)
		h.inTTY, h.secret = true, goodKey
		res := h.run("auth", "login", "-o", "json")
		assert.Equal(t, 1, res.code)
		assert.NotContains(t, res.err, "Chainstack API key:")
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
		assert.Contains(t, res.err, "--api-key-stdin")
	})

	t.Run("CHAINSTACK_API_KEY", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		res := h.run("auth", "login")
		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "instead of the stored key", "the env key is the stored one")
	})

	t.Run("--api-key and --api-key-stdin together", func(t *testing.T) {
		res := newHarness(t, api.URL).run("auth", "login", "--api-key", goodKey, "--api-key-stdin")
		assert.Equal(t, 1, res.code)
	})
}

func TestLogin_NoVerifySkipsTheAPI(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)

	res := h.run("auth", "login", "--api-key", "anything.key", "--no-verify")

	require.Equal(t, 0, res.code, res.err)
	assert.Nil(t, decode(t, res.out)["organization"])
	assert.Equal(t, 0, api.requests)
	assert.FileExists(t, h.configPath())
}

func TestLogin_StoresNoAPIURL(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL+"/")

	// --api-url is gone: CHAINSTACK_API_URL is the one way to point a run elsewhere
	res := h.run("auth", "login", "--api-key", goodKey, "--api-url", api.URL)
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["message"], "unknown flag")

	// A login stores only the key; the URL comes from the environment, per run
	res = h.run("auth", "login", "--api-key", goodKey)
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, api.URL, decode(t, res.out)["api_url"])
	data, err := os.ReadFile(h.configPath())
	require.NoError(t, err)
	assert.NotContains(t, string(data), "api-url")

	// Without CHAINSTACK_API_URL, the default
	delete(h.env, "CHAINSTACK_API_URL")
	res = h.run("auth", "login", "--api-key", goodKey, "--no-verify")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "https://api.chainstack.com", decode(t, res.out)["api_url"])

	// And a bad CHAINSTACK_API_URL is refused before any request
	h.env["CHAINSTACK_API_URL"] = "api.chainstack.com"
	requests := api.requests
	res = h.run("auth", "login", "--api-key", goodKey)
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "CHAINSTACK_API_URL isn't an http or https URL", errorOf(t, res.err)["message"])
	assert.Equal(t, requests, api.requests)
}

func TestStatus(t *testing.T) {
	api := newFakeAPI(t, nil)

	t.Run("no key exits 4", func(t *testing.T) {
		res := newHarness(t, api.URL).run("auth", "status")
		assert.Equal(t, 4, res.code)
		assert.Equal(t, "not_authenticated", errorOf(t, res.err)["code"])
	})

	t.Run("an env key reports env", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		res := h.run("auth", "whoami")
		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "env", decode(t, res.out)["key_source"])
	})

	t.Run("a rejected env key names the variable", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = "bad.key"
		res := h.run("auth", "status")
		assert.Equal(t, 4, res.code)
		assert.Contains(t, res.err, "CHAINSTACK_API_KEY was rejected")
	})

	t.Run("a terminal gets a table", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		h.outTTY = true
		res := h.run("auth", "status")
		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.out, "ORGANIZATION  Acme (RG-123456)")
		assert.Contains(t, res.out, "KEY           abc123…")
	})

	t.Run("--fields keeps only those", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		res := h.run("auth", "status", "--fields", "key_source,api_url")
		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, `{"schema":"chainstack/v1","key_source":"env","api_url":"`+api.URL+`"}`+"\n", res.out)

		res = h.run("auth", "status", "--fields", "nope")
		assert.Equal(t, 1, res.code)
		assert.Contains(t, res.err, "organization, api_url, key_prefix, key_source")
	})

	t.Run("YAML in a terminal still gets a JSON error", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.outTTY, h.errTTY = true, true
		res := h.run("auth", "status", "-o", "yaml")
		assert.Equal(t, 4, res.code)
		assert.Equal(t, "not_authenticated", errorOf(t, res.err)["code"])
	})
}

func TestStatus_TransientFailuresExitTwo(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		header   string
		body     string
		wantCode string
		wantMsg  string
	}{
		{"429", http.StatusTooManyRequests, "45", `{"error":{"code":"throttled","message":"Slow down."}}`, "throttled", "Slow down."},
		{"HTML 502", http.StatusBadGateway, "", "<html>gateway</html>", "server_error", "non-JSON response (HTTP 502)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			h := newHarness(t, api.URL)
			h.env["CHAINSTACK_API_KEY"] = goodKey

			res := h.run("auth", "status", "--verbose")

			assert.Equal(t, 2, res.code)
			assert.Contains(t, res.err, `"code":"`+tc.wantCode+`"`)
			assert.Contains(t, res.err, tc.wantMsg)
			assert.Contains(t, res.err, `{"request":{"method":"GET","path":"/v2/organization/"`, "--verbose logs the request")
			assert.NotContains(t, res.err, secretBit)
			for _, line := range strings.Split(strings.TrimSuffix(res.err, "\n"), "\n") {
				assert.True(t, json.Valid([]byte(line)), "every stderr line is JSON: %s", line)
			}
		})
	}

	t.Run("429 carries retry_after", func(t *testing.T) {
		api := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "45") // over the 30 seconds a read waits out
			w.WriteHeader(http.StatusTooManyRequests)
		})
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		res := h.run("auth", "status")
		errObj := errorOf(t, res.err)
		assert.InDelta(t, 45, errObj["retry_after"], 0)
	})

	t.Run("an unreachable API is a network error", func(t *testing.T) {
		api := newFakeAPI(t, nil)
		api.Close()
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		res := h.run("auth", "status")
		assert.Equal(t, 2, res.code)
		assert.Contains(t, res.err, `"code":"network_error"`)
	})
}

func TestLogout(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	require.Equal(t, 0, h.run("auth", "login", "--api-key", goodKey).code)

	res := h.run("auth", "logout")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","context":"cloud","key_removed":true}`, res.out)
	assert.Equal(t, 4, h.run("auth", "status").code, "the key is gone")

	// A second logout still succeeds, and warns when the env key stays in use
	h.env["CHAINSTACK_API_KEY"] = goodKey
	res = h.run("auth", "logout")
	assert.Equal(t, 0, res.code)
	assert.Equal(t, false, decode(t, res.out)["key_removed"])
	assert.Contains(t, res.err, "CHAINSTACK_API_KEY is set")
}

func TestContextSelection(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)

	res := h.run("auth", "status", "--context", "prod")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.err, "Valid contexts: cloud.")

	h.env["CHAINSTACK_CONTEXT"] = "prod"
	assert.Equal(t, 1, h.run("auth", "status").code)
}

func TestVersionAndCompletion(t *testing.T) {
	h := newHarness(t, "")

	res := h.run("version")
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "chainstack/v1", got["schema"])
	assert.Equal(t, "dev", got["version"])

	for _, shell := range []string{"bash", "zsh", "fish"} {
		res = h.run("completion", shell)
		require.Equal(t, 0, res.code, shell)
		assert.Contains(t, res.out, "chainstack", shell)
	}
	assert.Equal(t, 1, h.run("completion", "powershell").code)
}

func TestCompletion_ARefusedArgumentIsNotRepeated(t *testing.T) {
	h := newHarness(t, "")

	for _, args := range [][]string{{"completion", "not.a.key"}, {"completion"}, {"completion", "bash", "not.a.key"}} {
		res := h.run(args...)
		require.Equal(t, 1, res.code, args)
		assert.NotContains(t, res.out+res.err, "not.a.key", args)
		assert.Contains(t, res.err, "takes one shell", args)
	}
}

func TestStateChangingCommandsCheckFieldsFirst(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)

	// Given a typo in --fields, login stores nothing
	res := h.run("auth", "login", "--api-key", goodKey, "--fields", "bogus")
	assert.Equal(t, 1, res.code)
	assert.NoFileExists(t, h.configPath())

	// And logout keeps the key
	require.Equal(t, 0, h.run("auth", "login", "--api-key", goodKey).code)
	res = h.run("auth", "logout", "--fields", "bogus")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, 0, h.run("auth", "status").code, "the key is still stored")
}

func TestStatus_BadAPIURLIsTheCallersToFix(t *testing.T) {
	h := newHarness(t, "foo")
	h.env["CHAINSTACK_API_KEY"] = goodKey

	res := h.run("auth", "status")

	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
	assert.Contains(t, res.err, "CHAINSTACK_API_URL")
}

func TestEarlyErrorsHonourAnExplicitOutputFlag(t *testing.T) {
	// Given a terminal and CHAINSTACK_OUTPUT=table, an explicit -o json still
	// gets a JSON error when the run fails before flags finish parsing
	h := newHarness(t, "")
	h.env["CHAINSTACK_OUTPUT"] = "table"
	h.outTTY, h.errTTY = true, true
	for _, args := range [][]string{
		{"-o", "json", "nope"},
		{"version", "--bogus", "-o", "json"},
		{"--output=json", "nope"},
		{"-ojson", "nope"},
	} {
		res := h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"], args)
	}
}

// refuseConnections is a transport that fails every request the way an
// unreachable host does, with no network, proxy or DNS involved.
type refuseConnections struct{}

func (refuseConnections) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

// recordRequests is a transport that records each request's host and refuses
// the connection, so a test can tell whether the key was sent anywhere.
type recordRequests struct{ hosts *[]string }

func (r recordRequests) RoundTrip(req *http.Request) (*http.Response, error) {
	*r.hosts = append(*r.hosts, req.URL.Host)
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

func TestKeyDestination_PlainHTTPToAnotherMachineIsRefused(t *testing.T) {
	var hosts []string
	h := newHarness(t, "http://api.example.test")
	h.env["CHAINSTACK_API_KEY"] = goodKey
	h.transport = recordRequests{&hosts}

	for _, args := range [][]string{{"auth", "status", "--verbose"}, {"nodes", "list"}, {"auth", "login", "--api-key-stdin"}} {
		h.stdin = goodKey + "\n"
		res := h.run(args...)
		require.Equal(t, 1, res.code, args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "invalid", errObj["code"], args)
		assert.Equal(t, "CHAINSTACK_API_URL is plain http:// to api.example.test, so the API key would cross the network "+
			"unencrypted; nothing was sent", errObj["message"], args)
		assert.Equal(t, "Use https://, or set CHAINSTACK_ALLOW_HTTP=1 if you mean to send it unencrypted.", errObj["hint"], args)
		assert.NotContains(t, res.err, `{"request"`, args)
	}
	assert.Empty(t, hosts, "the key went nowhere")

	// auth login --no-verify sends nothing, so it stores the key; commands that send it are refused
	h.stdin = goodKey + "\n"
	res := h.run("auth", "login", "--api-key-stdin", "--no-verify")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, hosts, "nothing sent")
	assert.Equal(t, 1, h.run("nodes", "list").code)
	assert.Empty(t, hosts)

	// An opt-in value other than on doesn't count
	h.env["CHAINSTACK_ALLOW_HTTP"] = "maybe"
	assert.Equal(t, 1, h.run("auth", "status").code)
	assert.Empty(t, hosts)
}

func TestKeyDestination_AnotherHTTPSHostIsNamedAndLocalhostIsExempt(t *testing.T) {
	var hosts []string
	h := newHarness(t, "https://api.example.test")
	h.env["CHAINSTACK_API_KEY"] = goodKey
	h.transport = recordRequests{&hosts}

	res := h.run("auth", "status")
	assert.Equal(t, 2, res.code, "sent, and the connection refused")
	assert.Contains(t, res.err, `{"warning":{"message":"Sending the API key to api.example.test, not api.chainstack.com: CHAINSTACK_API_URL is set."}}`)
	assert.Equal(t, []string{"api.example.test"}, hosts)

	for _, local := range []string{"http://127.0.0.1:1", "http://localhost:1", "http://[::1]:1", "https://127.0.0.1:1", "https://localhost:1"} {
		h.env["CHAINSTACK_API_URL"] = local
		res = h.run("auth", "status")
		assert.Equal(t, 2, res.code, local)
		assert.NotContains(t, res.err, "warning", local)
	}
}

func TestKeyDestination_OnlyLocalhostAsGoSpellsItIsExempt(t *testing.T) {
	// Go's proxy rules skip only the lower-case host localhost and loopback IPs;
	// any other spelling can go through HTTP_PROXY, so it's another machine here.
	var hosts []string
	h := newHarness(t, "")
	h.env["CHAINSTACK_API_KEY"] = goodKey
	h.transport = recordRequests{&hosts}

	for _, other := range []string{"http://LOCALHOST:8080", "http://Localhost:8080", "http://localhost.:8080", "http://localhost.example.test"} {
		h.env["CHAINSTACK_API_URL"] = other
		res := h.run("auth", "status")
		assert.Equal(t, 1, res.code, other)
		assert.Contains(t, errorOf(t, res.err)["message"], "is plain http://", other)
	}
	assert.Empty(t, hosts, "the key went nowhere")

	// The default host with its port, in any case, isn't another API URL
	for _, def := range []string{"https://api.chainstack.com:443", "https://API.chainstack.com"} {
		h.env["CHAINSTACK_API_URL"] = def
		res := h.run("auth", "status")
		assert.NotContains(t, res.err, "warning", def)
	}
}

func TestPlainHTTPWarningIsAJSONLineWithJSONOutput(t *testing.T) {
	// Given a non-loopback http:// URL, opted in to, whose connection is refused
	h := newHarness(t, "http://api.example.test")
	h.env["CHAINSTACK_API_KEY"] = goodKey
	h.env["CHAINSTACK_ALLOW_HTTP"] = "1"
	h.transport = refuseConnections{}
	h.errTTY = true

	// When status runs with JSON output and --verbose
	res := h.run("auth", "status", "-o", "json", "--verbose")

	// Then stderr is warning, request and error — each one JSON line
	lines := strings.Split(strings.TrimSuffix(res.err, "\n"), "\n")
	require.Len(t, lines, 3, res.err)
	for _, line := range lines {
		assert.True(t, json.Valid([]byte(line)), line)
	}
	assert.Contains(t, lines[0], `{"warning":{"message":"Sending the API key over plain HTTP to api.example.test (CHAINSTACK_ALLOW_HTTP is set)"}}`)
	assert.Contains(t, lines[1], `{"request":`)
	assert.Equal(t, "network_error", errorOf(t, lines[2])["code"])
	assert.Equal(t, 2, res.code)
}
