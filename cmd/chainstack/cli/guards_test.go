package cli_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// appendNode puts a node in the fake, as a create the client never heard
// back from would; the caller holds api.mu.
func (api *nodeWritesAPI) appendNode(name string) {
	api.nodes = append(api.nodes, map[string]any{
		"id": fmt.Sprintf("ND-%d", api.nextID), "name": name, "network": "ethereum-sepolia-testnet",
		"protocol": "ethereum", "project": "PR-1", "cloud": "CC-0016", "region": "global1",
		"provider": "chainstack_global", "status": "running", "blockchain": "BC-1",
		"details": map[string]any{"https_endpoint": fmt.Sprintf("https://nd-%d.p2pify.com/%s", api.nextID, writeKey)},
	})
	api.nextID++
}

func TestNodesCreate_ReuseExisting(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)
	api.set(func(api *nodeWritesAPI) { api.statuses["ND-1"] = []string{"running"} })

	// The same create again, with --reuse-existing, returns the node
	res := h.run(create("--reuse-existing", "--wait")...)
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "ND-1", decode(t, res.out)["id"])
	assert.Equal(t, "running", decode(t, res.out)["status"], "--wait applies to the node returned")
	assert.Contains(t, res.err, `Node ND-1 in PR-1 is already named \"eth-ci\", so it's returned and nothing was created (--reuse-existing).`)
	assert.Equal(t, []string{"POST /v2/nodes/"}, api.writes(), "nothing sent the second time")

	// The dry run says so
	res = h.run(create("--reuse-existing", "--dry-run")...)
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"name":"duplicate","result":"info","detail":"ND-1 is already named \"eth-ci\": --reuse-existing returns it, and nothing is sent"`)

	// Without it, the refusal points to it
	res = h.run(create()...)
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["hint"], "--reuse-existing")

	// Two nodes with the name: neither is returned
	require.Equal(t, 0, h.run(create("--allow-duplicate")...).code)
	res = h.run(create("--reuse-existing")...)
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, `2 nodes in PR-1 are named "eth-ci": ND-1, ND-2; --reuse-existing needs exactly one`, errObj["message"])

	// It doesn't go with --allow-duplicate
	res = h.run(create("--reuse-existing", "--allow-duplicate")...)
	assert.Equal(t, 1, res.code)
	assert.Equal(t, 2, api.count(), "the refused run made nothing")
}

func TestNodesCreate_AnUnconfirmedCreateIsLookedFor(t *testing.T) {
	t.Run("the node appears a little later: --reuse-existing returns it", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		// The create's answer never arrives, and the node shows only in the
		// second list after it: the first look finds nothing.
		api.set(func(api *nodeWritesAPI) { api.failWrite = failDropThenAppear })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--reuse-existing")...)

		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "ND-1", decode(t, res.out)["id"])
		assert.Contains(t, res.err, "The API didn't confirm the create. Looking for a node named")
		assert.Contains(t, res.err, `Node ND-1 named \"eth-ci\" appeared in PR-1 after the create was sent; returning it (--reuse-existing).`)
		assert.Equal(t, 1, api.count())
	})

	t.Run("the node appears: without --reuse-existing it's named, never reported as created", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) { api.failWrite = failDropAfterApply })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create()...)

		assert.Equal(t, 2, res.code)
		assert.Empty(t, res.out)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Contains(t, errObj["hint"], "run the same create with --reuse-existing to use it")
	})

	t.Run("a 201 that can't be read, and the node appears: accepted, and named", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) { api.failWrite = failCutAfterApply })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create()...)

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Equal(t, `the API accepted the change, but its answer couldn't be read; `+
			`a node named "eth-ci" appeared in the project after it: ND-1, probably this one`, errObj["message"])
		assert.Equal(t, 1, api.count())
	})

	t.Run("a 201 that can't be read, and no node appears yet: never 'probably wasn't made'", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) { api.failWrite = failCutNotListed })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--reuse-existing")...)

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, `the API accepted the change, but its answer couldn't be read; `+
			`no node named "eth-ci" has appeared in the project yet, after 50ms`, errObj["message"])
		assert.Equal(t, "Don't run the create again yet: run `chainstack nodes list --project PR-1 --name eth-ci` "+
			"in a few minutes to find the node.", errObj["hint"])
		assert.NotContains(t, errObj["hint"], "--reuse-existing", "a create run again now would make a second node")
	})

	t.Run("the search itself fails: nothing is known, never 'probably wasn't made'", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) {
			api.failWrite = failDrop
			api.listsFail = true
		})

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create()...)

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Contains(t, errObj["message"], "looking for the node failed too, so whether it was made isn't known")
		assert.NotContains(t, errObj["message"], "probably wasn't made")
		assert.Contains(t, errObj["hint"], "Wait a few minutes, then run `chainstack nodes list --project PR-1 --name eth-ci`",
			"nothing is known, so check later, not now")
	})

	t.Run("no node appears: it probably wasn't made", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) { api.failWrite = failDrop })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create()...)

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Contains(t, errObj["message"], `no node named "eth-ci" appeared in the project within 50ms, so it probably wasn't made`)
		assert.Contains(t, errObj["hint"], "--reuse-existing to try again safely")
		assert.Zero(t, api.count())
	})
}

func TestNodesDelete_NodesNotCreatedWithAKeyAreGuarded(t *testing.T) {
	for _, tc := range []struct {
		creator, says string
		v1Lags        bool
	}{
		{"person", "was created in the console", false},
		{"none", "has no recorded creator", false},
		{"", "has no recorded creator", true}, // v1 doesn't have the node
	} {
		t.Run(tc.says+fmt.Sprint(tc.v1Lags), func(t *testing.T) {
			api := newNodeWritesAPI(t)
			h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
			require.Equal(t, 0, h.run(create()...).code)
			api.set(func(api *nodeWritesAPI) {
				api.creators = map[string]string{"ND-1": tc.creator}
				api.v1Lags = tc.v1Lags
			})

			// --yes isn't enough
			res := h.run("nodes", "delete", "ND-1", "--yes")
			assert.Equal(t, 1, res.code)
			errObj := errorOf(t, res.err)
			assert.Equal(t, "protected", errObj["code"])
			assert.Equal(t, "ND-1 "+tc.says+", not with an API key, so it isn't deleted without --allow-console-created", errObj["message"])
			assert.Equal(t, "ND-1", errObj["resource_id"])

			// The dry run says why
			res = h.run("nodes", "delete", "ND-1", "--yes", "--dry-run")
			assert.Equal(t, 1, res.code)
			assert.Contains(t, res.out, `"name":"creator","result":"fail"`)

			// In a terminal, the prompt says who made it, and yes deletes it
			h.inTTY, h.errTTY = true, true
			h.stdin = "n\n"
			res = h.run("nodes", "delete", "ND-1", "-o", "table")
			assert.Equal(t, 1, res.code)
			assert.Contains(t, res.err, `Delete node ND-1 ("eth-ci")? It `+tc.says+`, not with an API key. It stops, and its endpoints stop answering. [y/N]`)
			h.inTTY, h.errTTY = false, false
			assert.Equal(t, 1, api.count(), "nothing deleted so far")

			// --allow-console-created with --yes deletes it
			res = h.run("nodes", "delete", "ND-1", "--yes", "--allow-console-created")
			require.Equal(t, 0, res.code, res.err)
			assert.Zero(t, api.count())
		})
	}
}

func TestNodesDelete_NodesCreatedWithAKeyNeedOnlyYes(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	res := h.run("nodes", "delete", "ND-1", "--yes", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"name":"creator","result":"pass","detail":"ND-1 was created with an API key"`)

	res = h.run("nodes", "delete", "ND-1", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.Zero(t, api.count())
}
