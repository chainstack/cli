package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const eraseLine = "\r\033[K"

func TestNodesList_ShowsProgressInATerminal(t *testing.T) {
	// Given 3 nodes, 2 a page, and stderr a terminal
	h := nodesHarness(t, newNodesAPI(t))
	h.errTTY = true

	// When listing them as JSON
	res := h.run("nodes", "list", "--json")

	// Then stderr showed the progress and erased it before the result
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, eraseLine+"Fetched 2 of 3 nodes…"+eraseLine, res.err)
	assert.Len(t, items(t, res.out), 3)
}

func TestNodesList_NoProgressWithoutATerminal(t *testing.T) {
	for name, setup := range map[string]func(h *harness){
		"stderr isn't a terminal": func(*harness) {},
		"TERM=dumb":               func(h *harness) { h.errTTY = true; h.env["TERM"] = "dumb" },
	} {
		h := nodesHarness(t, newNodesAPI(t))
		setup(h)

		res := h.run("nodes", "list", "--json")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "Fetched", name)
		assert.NotContains(t, res.err, "\r", name)
	}
}
