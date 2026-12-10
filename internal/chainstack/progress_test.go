package chainstack_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
)

const erase = "\r\033[K"

func TestProgress_OtherOutputErasesTheLineFirst(t *testing.T) {
	var errOut bytes.Buffer
	p := chainstack.NewPrinter(io.Discard, &errOut, chainstack.FormatTable, false)
	p.ProgressLine = true

	p.Progress("Fetched %s of %s nodes…", "2", "3")
	p.Progress("Fetched %s of %s nodes…", "3", "3")
	p.Warning("careful")
	p.ProgressDone() // nothing shows: nothing to erase

	assert.Equal(t, erase+"Fetched 2 of 3 nodes…"+erase+"Fetched 3 of 3 nodes…"+erase+"! careful\n", errOut.String())
}

func TestProgress_AResultErasesTheLine(t *testing.T) {
	var out, errOut bytes.Buffer
	p := chainstack.NewPrinter(&out, &errOut, chainstack.FormatJSON, false)
	p.ProgressLine = true

	p.Progress("Fetched 1 project…")
	require.NoError(t, p.Resource(chainstack.NewObject().Set("id", "PR-1"), nil))

	assert.Equal(t, erase+"Fetched 1 project…"+erase, errOut.String())
	assert.JSONEq(t, `{"schema":"chainstack/v1","id":"PR-1"}`, out.String())
}

func TestProgress_OnlyWhenAsked(t *testing.T) {
	var errOut bytes.Buffer
	p := chainstack.NewPrinter(io.Discard, &errOut, chainstack.FormatTable, false)

	p.Progress("Fetched 1 of 2 nodes…")
	p.ProgressDone()

	assert.Empty(t, errOut.String())
}

func TestProgress_IsTerminalSafe(t *testing.T) {
	var errOut bytes.Buffer
	p := chainstack.NewPrinter(io.Discard, &errOut, chainstack.FormatTable, false)
	p.ProgressLine = true

	p.Progress("%s", "x\033]0;pwned\a")

	assert.NotContains(t, errOut.String(), "\033]0")
}

func TestThousands(t *testing.T) {
	for n, want := range map[int]string{0: "0", 7: "7", 999: "999", 1000: "1,000", 12345: "12,345", 1234567: "1,234,567", -1234: "-1,234"} {
		assert.Equal(t, want, chainstack.Thousands(n), n)
	}
}
