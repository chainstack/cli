package cli_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNames_TheAPIsLengthLimitAndVisibleCharacters(t *testing.T) {
	h := newHarness(t, "")
	long := strings.Repeat("é", 256) // characters, not bytes
	zeroWidth := "\u200b\u200b\u200b"

	for _, prefix := range [][]string{
		{"projects", "create", "--dry-run"},
		{"projects", "update", "PR-1", "--dry-run"},
		{"nodes", "create", "--project", "PR-1", "--network", "ethereum-mainnet", "--dry-run"},
		{"nodes", "update", "ND-1", "--dry-run"},
	} {
		for _, tc := range []struct{ name, message string }{
			{long, "--name is 256 characters; a "},
			{zeroWidth, "--name has no visible characters"},
			{"\u200b \u00a0\u2060", "--name has no visible characters"},
			{"\u3164\u3164", "--name has no visible characters"},        // HANGUL FILLER
			{"\u115f\u1160\uffa0", "--name has no visible characters"},  // the other Hangul fillers
			{"\u2800\u2800\u2800", "--name has no visible characters"},  // BRAILLE PATTERN BLANK
			{"\u3164 \u2800\u200b", "--name has no visible characters"}, // mixed
			{"\ufffc\ufffc", "--name has no visible characters"},        // OBJECT REPLACEMENT CHARACTER
		} {
			res := h.run(append(prefix, "--name", tc.name)...)
			require.Equal(t, 1, res.code, prefix)
			errObj := errorOf(t, res.err)
			assert.Equal(t, "invalid", errObj["code"], prefix)
			assert.Contains(t, errObj["message"], tc.message, prefix)
			assert.NotContains(t, res.out+res.err, tc.name, "the name isn't repeated")
		}

		// 255 characters, an emoji, and a name with a zero-width space among
		// letters pass the name check; with no key, the command then stops at exit 4.
		for _, name := range []string{strings.Repeat("é", 255), "🚀", "a\u200bb", "한국어", "\u3164x", "⠁"} {
			res := h.run(append(prefix, "--name", name)...)
			assert.Equal(t, 4, res.code, "%v %q: %s", prefix, name, res.err)
		}
	}
}
