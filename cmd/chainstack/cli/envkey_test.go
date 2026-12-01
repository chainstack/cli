package cli_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	storedKey       = "st0red99.another-s3cret"
	storedSecretBit = "another-s3cret"
)

func TestEnvKey_OverridingAStoredKeyIsAWarningOnEveryCommand(t *testing.T) {
	// Given a stored key, and a different one exported in the environment
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	require.Equal(t, 0, h.run("auth", "login", "--api-key", storedKey, "--no-verify").code)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	// When a command calls the API
	res := h.run("auth", "status")

	// Then it uses the environment's key, and says which stored key it isn't using
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "env", decode(t, res.out)["key_source"])
	warning, ok := decode(t, res.err)["warning"].(map[string]any)
	require.True(t, ok, res.err)
	assert.Equal(t, "Using CHAINSTACK_API_KEY (key abc123…), not the stored key (st0red99…) for context \"cloud\". "+
		"Unset CHAINSTACK_API_KEY to use the stored key, or run `chainstack auth logout` to remove it.", warning["message"])
	assert.NotContains(t, res.out+res.err, secretBit)
	assert.NotContains(t, res.out+res.err, storedSecretBit)
}

func TestEnvKey_NoWarningWhenThereIsNothingToConfuse(t *testing.T) {
	api := newFakeAPI(t, nil)

	// The environment's key only
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	res := h.run("auth", "status")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.err)

	// The same key in both places
	require.Equal(t, 0, h.run("auth", "login", "--api-key", goodKey).code)
	res = h.run("auth", "status")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.err)
}

func TestEnvKey_LoginNamesBothKeys(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	res := h.run("auth", "login", "--api-key", storedKey, "--no-verify", "-o", "table")

	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.err, "CHAINSTACK_API_KEY is set (key abc123…), so commands use it, not the key just stored (st0red99…).")
	assert.False(t, strings.Contains(res.err, storedSecretBit) || strings.Contains(res.err, secretBit))
}

func TestAPIKey_WithSpacesOrLineBreaksIsRefusedBeforeSending(t *testing.T) {
	// Something other than a key, pasted where a key goes: a line from a chat, say
	const pasted = "Two changes need your OK:\n1. The skill's CI example"

	t.Run("auth login", func(t *testing.T) {
		api := newFakeAPI(t, nil)
		h := newHarness(t, api.URL)
		h.stdin = pasted

		res := h.run("auth", "login", "--api-key-stdin")

		assert.Equal(t, 4, res.code, "needs a valid key")
		errObj := errorOf(t, res.err)
		assert.Equal(t, "the API key has spaces, line breaks or other characters an API key doesn't have, so it wasn't sent", errObj["message"])
		assert.Contains(t, errObj["hint"], "console")
		assert.NotContains(t, res.err, "Two changes", "never echoed")
		assert.Equal(t, 0, api.requests, "nothing was sent")
	})
	t.Run("CHAINSTACK_API_KEY", func(t *testing.T) {
		api := newFakeAPI(t, nil)
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = pasted

		res := h.run("nodes", "list")

		assert.Equal(t, 4, res.code)
		errObj := errorOf(t, res.err)
		assert.True(t, strings.HasPrefix(errObj["message"].(string), "CHAINSTACK_API_KEY has spaces"), errObj["message"])
		assert.Contains(t, errObj["hint"], "unset it")
		assert.Equal(t, 0, api.requests)
	})
	t.Run("a key that's fine still works", func(t *testing.T) {
		api := newFakeAPI(t, nil)
		h := newHarness(t, api.URL)
		h.stdin = "  " + goodKey + "\n" // surrounding whitespace is trimmed, as before

		res := h.run("auth", "login", "--api-key-stdin")

		assert.Equal(t, 0, res.code, res.err)
	})
}

func TestKeyLabel_NeverShowsAValueThatIsntAKey(t *testing.T) {
	// A password exported by mistake, dot and all, next to a stored key
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = "hunter 2.my password"

	res := h.run("auth", "login", "--api-key", goodKey)

	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.err, "hunter")
	assert.Contains(t, res.err, "CHAINSTACK_API_KEY is set, but not to an API key, so commands refuse it")
}

func TestEnvKey_ARejectedExportedKeyDoesntBlockLogin(t *testing.T) {
	const revoked = "r3v0ked1.no-longer-valid"
	api := newFakeAPI(t, nil)

	t.Run("a terminal prompts even with CHAINSTACK_API_KEY set", func(t *testing.T) {
		// Given a key exported in the shell profile that the API no longer accepts
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = revoked
		h.inTTY, h.errTTY, h.secret = true, true, goodKey

		// When the person runs auth login at a terminal
		res := h.run("auth", "login", "-o", "table")

		// Then it prompts, stores the pasted key, and says the export still wins
		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, "Chainstack API key:")
		assert.Contains(t, res.err, "CHAINSTACK_API_KEY is set (key r3v0ked1…), so commands use it, not the key just stored (abc123…).")
		assert.NotContains(t, res.out+res.err, "no-longer-valid")
		assert.NotContains(t, res.out+res.err, secretBit)
	})

	t.Run("with JSON output a terminal still uses CHAINSTACK_API_KEY", func(t *testing.T) {
		// stderr is JSON lines then, which a program may be reading: no prompt
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey
		h.inTTY, h.errTTY, h.secret = true, true, storedKey

		res := h.run("auth", "login", "-o", "json")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "Chainstack API key:")
		assert.Equal(t, "file", decode(t, res.out)["key_source"])
	})

	t.Run("outside a terminal a rejected CHAINSTACK_API_KEY is named", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = revoked

		res := h.run("auth", "login")

		assert.Equal(t, 4, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "the API key in CHAINSTACK_API_KEY was rejected, so it wasn't stored", errObj["message"])
		assert.Contains(t, errObj["hint"], "unset it")
		assert.NoFileExists(t, h.configPath())
		assert.NotContains(t, res.err, "no-longer-valid")
	})

	t.Run("with no stored key, the hint doesn't point to one", func(t *testing.T) {
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = revoked

		res := h.run("auth", "status")

		assert.Equal(t, 4, res.code)
		hint, _ := errorOf(t, res.err)["hint"].(string)
		assert.Equal(t, "CHAINSTACK_API_KEY was rejected. Unset it, remove it from your shell profile, "+
			"then run `chainstack auth login`.", hint)
	})

	t.Run("with a different stored key, the hint points to it", func(t *testing.T) {
		h := newHarness(t, api.URL)
		require.Equal(t, 0, h.run("auth", "login", "--api-key", goodKey).code)
		h.env["CHAINSTACK_API_KEY"] = revoked

		res := h.run("auth", "status")

		assert.Equal(t, 4, res.code)
		assert.Contains(t, errorOf(t, res.err)["hint"], "unset it to use the stored one")
	})
}
