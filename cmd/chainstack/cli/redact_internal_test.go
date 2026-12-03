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
	s.add("short.abc") // a part under minSecretPart stays: it could match ordinary text

	var out bytes.Buffer
	w := redactingWriter{w: &out, s: s}
	in := "key prefix01.0123456789abcdef, part 0123456789abcdef, prefix prefix01, short.abc and abc"
	n, err := w.Write([]byte(in))
	require.NoError(t, err)
	assert.Equal(t, len(in), n, "the caller's length, not the redacted one")
	assert.Equal(t, "key <redacted>, part <redacted>, prefix prefix01, <redacted> and abc", out.String())
}
