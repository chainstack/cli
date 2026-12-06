package cli_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyShown reports whether output carries the key or its secret part.
func keyShown(output string) bool {
	return strings.Contains(output, goodKey) || strings.Contains(output, "s3cr3t-part")
}

func TestRedaction_TheKeyIsReplacedInEveryOutput(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)

	// The key typed as a name or a description: a dry run prints the body it would send
	for _, args := range [][]string{
		{"projects", "create", "--name", goodKey, "--dry-run"},
		{"projects", "create", "--name", "staging", "--description", "key: " + goodKey, "--dry-run"},
		{"projects", "create", "--name", "s3cr3t-part", "--dry-run"},
	} {
		for _, format := range []string{"json", "table", "markdown", "yaml"} {
			res := h.run(append(args, "-o", format)...)
			require.Equal(t, 0, res.code, "%v %s: %s", args, format, res.err)
			assert.False(t, keyShown(res.out+res.err), "%v %s: %s", args, format, res.out)
			assert.Contains(t, res.out, "(redacted)", "%v %s", args, format)
		}
	}
}

func TestRedaction_AnErrorFromTheServerThatRepeatsTheKey(t *testing.T) {
	api := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid","message":"bad Authorization header: Bearer ` + r.Header.Get("Authorization")[len("Bearer "):] + `"}}`))
	})
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	for _, format := range []string{"json", "table"} {
		res := h.run("projects", "list", "-o", format, "--verbose")
		assert.Equal(t, 1, res.code, res.err)
		assert.False(t, keyShown(res.out+res.err), "%s: %s", format, res.err)
		assert.Contains(t, res.err, "bad Authorization header: Bearer (redacted)", format)
	}
}

func TestRedaction_ANetworkThatIsntANetworkNameIsntRepeated(t *testing.T) {
	const other = "zz9plural.zalpha-key" // shaped like a key, and not the one in use
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run("deployment-options", "list", "--network", other)
	assert.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.out+res.err, other)
	assert.Contains(t, res.err, "No deployment option is on the network given (not shown, in case it's a secret).")

	res = h.run("nodes", "create", "--name", "eth-ci", "--project", "PR-1", "--network", other, "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.NotContains(t, res.out+res.err, other)
	assert.Contains(t, res.out, "deployment-options doesn't offer the network given (not shown, in case it's a secret) to the organization")

	// A network name is still named
	res = h.run("deployment-options", "list", "--network", "zzz-unknown-net")
	assert.Contains(t, res.err, `No deployment option is on a network named \"zzz-unknown-net\".`)
}
