package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A resource's creator is a person's account: its email and name stay out of
// every format, so a markdown table pasted into a chat or a JSON log in CI
// carries who made it only as an id and a kind.
func TestCreator_NoPersonalDataInAnyFormat(t *testing.T) {
	nodes := newNodesAPI(t)
	projects := newReadsAPI(t)
	written := newProjectsAPI(t) // its creates return a creator with an email
	for _, format := range []string{"json", "yaml", "markdown", "table"} {
		for _, run := range []struct {
			name string
			res  result
		}{
			{"nodes get", nodesHarness(t, nodes).run("nodes", "get", "ND-1", "-o", format)},
			{"nodes list", nodesHarness(t, nodes).run("nodes", "list", "--wide", "-o", format)},
			{"projects get", readsHarness(t, projects).run("projects", "get", "PR-2", "-o", format)},
			{"projects list", readsHarness(t, projects).run("projects", "list", "--wide", "-o", format)},
			{"projects create", projectsHarness(t, written).run("projects", "create", "--name", "p-"+format, "-o", format)},
			{"projects create --reuse-existing", projectsHarness(t, written).run(
				"projects", "create", "--name", "p-"+format, "--reuse-existing", "-o", format)},
		} {
			require.Equal(t, 0, run.res.code, "%s -o %s: %s", run.name, format, run.res.err)
			out := run.res.out + run.res.err
			assert.NotContains(t, out, "dev@example.com", "%s -o %s", run.name, format)
			assert.NotContains(t, out, "Eloper", "%s -o %s", run.name, format)
		}
	}
}
