package cli_test

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

func TestLogin_AKeyPassedAsAnArgumentIsNotRepeated(t *testing.T) {
	// Given a key typed where an argument goes, as in `auth login $KEY` in CI
	for _, format := range []string{"table", "json"} {
		res := newHarness(t, "").run("auth", "login", goodKey, "-o", format)

		// Then it fails without echoing the key, and points at the safe ways in
		assert.Equal(t, 1, res.code, format)
		assert.NotContains(t, res.out+res.err, secretBit, format)
		assert.NotContains(t, res.out+res.err, "abc123", format)
		assert.Contains(t, res.err, "--api-key-stdin", format)
	}
}

func TestFlagErrors_AValueGivenToAFlagIsNotRepeated(t *testing.T) {
	// Given a key typed into a flag, as in `auth login --api-key-stdin=$KEY`,
	// where the sibling --api-key does take one
	h := newHarness(t, "")
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"auth", "login", "--api-key-stdin=" + goodKey}, "--api-key-stdin takes no value"},
		{[]string{"auth", "login", "--no-verify=" + goodKey}, "--no-verify takes no value"},
		{[]string{"nodes", "list", "--limit=" + goodKey}, "--limit takes a whole number"},
		{[]string{"nodes", "create", "--name", "x", "--project", "PR-1", "--network", "n", "--timeout=" + goodKey}, "--timeout takes a duration, as in 30s or 10m"},
		{[]string{"nodes", "list", "-k" + goodKey}, "unknown flag: -k"},
		{[]string{"nodes", "list", "---" + goodKey}, "bad flag syntax"},
	} {
		for _, format := range []string{"table", "json"} {
			res := h.run(append(tc.args, "-o", format)...)

			// Then it fails without echoing it, naming only the flag
			assert.Equal(t, 1, res.code, tc.args)
			assert.NotContains(t, res.out+res.err, secretBit, tc.args)
			assert.NotContains(t, res.out+res.err, "abc123", tc.args)
			if format == "json" {
				assert.Equal(t, tc.message, errorOf(t, res.err)["message"], tc.args)
			}
		}
	}
}

func TestNoArgs_ArgumentsAreNotRepeated(t *testing.T) {
	h := newHarness(t, "")
	for _, args := range [][]string{
		{"version", goodKey},
		{"nodes", "list", goodKey},
		{"projects", "create", goodKey, "--name", "x"},
		{"auth", "status", goodKey},
	} {
		res := h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.NotContains(t, res.err, secretBit, args)
		assert.Contains(t, errorOf(t, res.err)["message"], "takes no arguments", args)
	}
}

func TestUnknownCommand_SuggestsTheClosest(t *testing.T) {
	h := newHarness(t, "")
	for args, want := range map[string]string{
		"nodez":                "`chainstack nodes`",
		"nodes lst":            "`chainstack nodes list`",
		"projects gte":         "`chainstack projects get`",
		"access-rules creat":   "`chainstack access-rules create`",
		"deployment-options l": "`chainstack deployment-options list`",
	} {
		res := h.run(strings.Fields(args)...)
		assert.Equal(t, 1, res.code, args)
		errObj := errorOf(t, res.err)
		assert.Contains(t, errObj["hint"], "Did you mean "+want+"?", args)
		assert.Contains(t, errObj["hint"], "--help", args)
	}

	res := h.run("nodes", "frobnicate")
	assert.NotContains(t, errorOf(t, res.err)["hint"], "Did you mean", "nothing close")
}

func TestUnknownCommand_ATableErrorKeepsItsLines(t *testing.T) {
	res := newHarness(t, "").run("nodez", "-o", "table")

	assert.Equal(t, 1, res.code)
	assert.Equal(t, "✗ unknown command \"nodez\" for \"chainstack\"\n"+
		"  Did you mean `chainstack nodes`? Run `chainstack --help` for its commands.\n", res.err)
}

func TestUnknownCommand_ASecretLookingWordIsNotRepeated(t *testing.T) {
	for _, args := range [][]string{{goodKey}, {"auth", goodKey}, {"nodes", "x" + strings.Repeat("y", 40)}} {
		res := newHarness(t, "").run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.NotContains(t, res.err, args[len(args)-1], args)
		assert.Contains(t, errorOf(t, res.err)["message"], "has no such command", args)
	}
}

// failsAfter fails every write after the first n.
type failsAfter struct {
	n   int
	buf bytes.Buffer
}

func (w *failsAfter) Write(b []byte) (int, error) {
	if w.n == 0 {
		return 0, errors.New("stderr is gone")
	}
	w.n--
	return w.buf.Write(b)
}

func TestLogin_APromptedKeyStandsIfTheLineEndCantBeWritten(t *testing.T) {
	// Given a person at a terminal, and stderr failing after the prompt
	h := newHarness(t, "")
	stderr := &failsAfter{n: 1}
	var out bytes.Buffer
	io := h.io(&out, &bytes.Buffer{})
	io.Err = stderr
	io.InTTY, io.ErrTTY = true, true
	io.ReadSecret = func() (string, error) { return goodKey, nil }

	// When they type the key
	code := cli.Run([]string{"auth", "login", "--no-verify", "-o", "json"}, io)

	// Then the key is stored: the newline after it isn't part of reading it
	require.Equal(t, 0, code, stderr.buf.String())
	assert.Equal(t, "Chainstack API key: ", stderr.buf.String())
	assert.Equal(t, "abc123", decode(t, out.String())["key_prefix"])
}

// An API key typed in the wrong place never comes back in an error: not as an
// unknown flag, an output format, a --fields entry, or from a config file
// the decoder can't read.
func TestErrors_NeverRepeatAKeyTypedInTheWrongPlace(t *testing.T) {
	const key = "FAKEKEYzzTESTsecret0123456789"
	api := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"count":1,"next":null,"results":[{"id":"PR-1","name":"p"}]}`))
	})

	for _, args := range [][]string{
		{"projects", "list", "--" + key, "--json"},
		{"projects", "list", "--" + key + "=x", "--json"},
		{"projects", "list", "-o", key},
		{"projects", "list", "--json", "-o", key},
		{"nodes", "delete", "ND-1", "--fields", key, "--json"},
		{"projects", "list", "--fields", "id," + key, "--json"},
		{"projects", "get", "PR-1", "--fields", key, "--json"},
		{"projects", "list", "--context", key, "--json"},
		{"nodes", "list", "--type", key, "--json"},
		{"nodes", "list", "--archive", key, "--json"},
		{"nodes", "list", "--order-by", key, "--json"},
		{"access-rules", "list", "ND-1", "--type", key, "--json"},
		{"access-rules", "create", "ND-1", "--type", key, "--value", "203.0.113.4", "--dry-run", "--json"},
		{"access-rules", "update", "ND-1", "NAR-1", "--status", key, "--dry-run", "--json"},
	} {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey

		res := h.run(args...)

		assert.Equal(t, 1, res.code, "%v: %s", args, res.err)
		assert.NotContains(t, res.out+res.err, key, "%v", args)
	}

	for _, env := range []string{"CHAINSTACK_CONTEXT", "CHAINSTACK_API_URL"} {
		t.Run(env, func(t *testing.T) {
			h := newHarness(t, api.URL)
			h.env["CHAINSTACK_API_KEY"] = goodKey
			h.env[env] = key
			res := h.run("projects", "list", "--json")
			assert.Equal(t, 1, res.code, res.err)
			assert.NotContains(t, res.out+res.err, key)
		})
	}

	t.Run("CHAINSTACK_OUTPUT", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		h.env["CHAINSTACK_OUTPUT"] = key
		res := h.run("projects", "list")
		assert.Equal(t, 1, res.code, res.err)
		assert.NotContains(t, res.out+res.err, key)
	})

	t.Run("a config file the decoder can't read", func(t *testing.T) {
		h := newHarness(t, api.URL)
		require.NoError(t, os.MkdirAll(filepath.Dir(h.configPath()), 0o700))
		require.NoError(t, os.WriteFile(h.configPath(), []byte("null:\n  api-key: "+key+"\n"), 0o600))

		res := h.run("auth", "status", "--json")

		assert.Equal(t, 1, res.code, res.err)
		assert.Contains(t, errorOf(t, res.err)["message"], "can't parse")
		assert.NotContains(t, res.out+res.err, key)
	})

	t.Run("a YAML syntax error still says where", func(t *testing.T) {
		h := newHarness(t, api.URL)
		require.NoError(t, os.MkdirAll(filepath.Dir(h.configPath()), 0o700))
		require.NoError(t, os.WriteFile(h.configPath(), []byte("contexts:\n  cloud:\n api-key: \""+key+"\n"), 0o600))

		res := h.run("auth", "status", "--json")

		assert.Equal(t, 1, res.code, res.err)
		assert.Regexp(t, `can't parse .*\(line \d+\)`, errorOf(t, res.err)["message"])
		assert.NotContains(t, res.out+res.err, key)
	})
}
