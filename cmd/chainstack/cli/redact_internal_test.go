package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecrets_TheWholeKeyThenItsPart(t *testing.T) {
	s := &secrets{}
	s.add(" prefix01.0123456789abcdef \n")
	s.add("")
	s.add("short.abc") // too short to be a key: it stays

	var out bytes.Buffer
	w := redactingWriter{w: &out, s: s}
	in := "key prefix01.0123456789abcdef, part 0123456789abcdef, prefix prefix01, short.abc and abc"
	n, err := w.Write([]byte(in))
	require.NoError(t, err)
	assert.Equal(t, len(in), n, "the caller's length, not the redacted one")
	assert.Equal(t, "key <redacted>, part <redacted>, prefix prefix01, short.abc and abc", out.String())
}

func TestSecrets_OnlyKeyShapedValuesAndCutKeys(t *testing.T) {
	s := &secrets{}
	for _, notAKey := range []string{"1", "x.dummy", "nodotbutlong0123456789", "prefix01.short"} {
		s.add(notAKey)
	}
	assert.Empty(t, s.values, "not shaped like a key")
	assert.Equal(t, "version 1, x.dummy, 1 node", string(s.redact([]byte("version 1, x.dummy, 1 node"))), "output untouched")

	s.add("prefix01.0123456789abcdef")
	for in, want := range map[string]string{
		"Response body: bad header prefix01.0123456789ab…": "Response body: bad header prefix01.<redacted>",
		"key prefix01…":            "key prefix01…", // the public prefix stays
		"cut early prefix01.0123…": "cut early prefix01.<redacted>",
		"cut at prefix01.012…":     "cut at prefix01.012…", // too little of it to tell
	} {
		assert.Equal(t, want, string(s.redact([]byte(in))), in)
	}

	var none *secrets
	none.add("prefix01.0123456789abcdef")
	assert.Equal(t, "as is", string(none.redact([]byte("as is"))), "a nil secrets redacts nothing")
}
