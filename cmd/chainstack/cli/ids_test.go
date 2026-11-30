package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// An id that could change the request's path is refused before anything is
// sent: the API resolves an escaped ../, so ND-1/../../projects/PR-1 would
// reach a project. The error never repeats the id, which may be an API key
// typed in the wrong place.
func TestIDs_ThatCouldChangeThePathAreRefusedBeforeSending(t *testing.T) {
	bad := []string{
		"ND-1/../../projects/PR-1", "ND-1/..", "..", ".", "ND-1\\..", "ND 1", "ND-1?x=1", "ND-1#x",
		"%2e%2e", "ND-1%2F..", goodKey, // a key pasted where an id goes
	}
	for _, id := range bad {
		for _, cmd := range []struct {
			args []string
			read bool // reads take no --dry-run
		}{
			{[]string{"nodes", "get", id}, true},
			{[]string{"nodes", "update", id, "--name", "x"}, false},
			{[]string{"nodes", "delete", id, "--yes", "--allow-console-created"}, false},
			{[]string{"nodes", "create", "--name", "x", "--project", id, "--network", "ethereum-mainnet"}, false},
			{[]string{"projects", "get", id}, true},
			{[]string{"projects", "update", id, "--name", "x"}, false},
			{[]string{"projects", "delete", id, "--yes"}, false},
			{[]string{"access-rules", "list", id}, true},
			{[]string{"access-rules", "get", id, "NAR-1"}, true},
			{[]string{"access-rules", "get", "ND-1", id}, true},
			{[]string{"access-rules", "create", id, "--type", "ip", "--value", "203.0.113.4"}, false},
			{[]string{"access-rules", "update", "ND-1", id, "--status", "activated"}, false},
			{[]string{"access-rules", "delete", "ND-1", id, "--yes"}, false},
			{[]string{"access-rules", "set-status", id, "--status", "activated"}, false},
		} {
			api := newFakeAPI(t, nil)
			h := newHarness(t, api.URL)
			h.env["CHAINSTACK_API_KEY"] = goodKey
			args := cmd.args
			if !cmd.read {
				args = append(args, "--dry-run")
			}

			res := h.run(args...)

			assert.Equal(t, 1, res.code, "%v: %s", args, res.err)
			assert.Equal(t, "invalid", errorOf(t, res.err)["code"], "%v", args)
			assert.Equal(t, 0, api.requests, "%v sent a request", args)
			if id != "." && id != ".." {
				assert.NotContains(t, res.out+res.err, id, "%v repeats the id", args)
			}
			assert.NotContains(t, res.out+res.err, secretBit, "%v", args)
		}
	}
}

func TestIDs_AsListedAreAccepted(t *testing.T) {
	api := newFakeAPI(t, nil)
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	for _, id := range []string{"ND-123-456-789", "nd-123-456-789", "PR-1", "CC-0016"} {
		res := h.run("projects", "get", id)
		assert.NotEqual(t, "invalid", errorOf(t, res.err)["code"], id)
	}
}
