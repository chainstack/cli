package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each node's key is in its endpoint URLs, as in production; node 3's v1 key
// may be missing, so only the URL rule can mask its token.
var nodeKeys = []string{"", "k1k1k1k1k1k1k1k1k1k1k1k1k1k1k1k1", "k2k2k2k2k2k2k2k2k2k2k2k2k2k2k2k2", "k3k3k3k3k3k3k3k3k3k3k3k3k3k3k3k3"}

const nodePassword = "p4ssw0rd-value"

type testNode struct {
	id, name, status, protocol, network, project, cloud, region, provider string
	kind, client, created                                                 string
	archive                                                               bool
}

var testNodes = []testNode{
	{"ND-1", "eth-main", "running", "ethereum", "ethereum-mainnet", "PR-1", "CC-0016", "global1", "chainstack_global", "shared", "geth", "2026-03-01T00:00:00Z", false},
	{"ND-2", "Sol-Archive", "stopped", "solana", "solana-mainnet", "PR-2", "CC-0025", "ash1", "chainstack_managed", "dedicated", "agave", "2025-05-06T00:00:00Z", true},
	{"ND-3", "eth-sepolia", "running", "ethereum", "ethereum-sepolia-testnet", "PR-1", "CC-0016", "global1", "chainstack_global", "shared", "geth", "2026-03-01T00:00:00.5Z", false},
}

func (n testNode) key() string {
	i, _ := strconv.Atoi(strings.TrimPrefix(n.id, "ND-"))
	return nodeKeys[i]
}

func (n testNode) v2() json.RawMessage {
	host := strings.ToLower(n.id)
	return json.RawMessage(fmt.Sprintf(`{"id":%q,"name":%q,"network":%q,"protocol":%q,"project":%q,"cloud":%q,`+
		`"region":%q,"provider":%q,"status":%q,"details":{"api_namespaces":["eth"],`+
		`"https_endpoint":"https://%s.p2pify.com/%s","wss_endpoint":"wss://ws-%s.p2pify.com/%s","grpc_x_token":%q},`+
		`"blockchain":"BC-1"}`,
		n.id, n.name, n.network, n.protocol, n.project, n.cloud, n.region, n.provider, n.status,
		host, n.key(), host, n.key(), n.key()))
}

func (n testNode) v1() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%q,"name":%q,"organization":{"id":"RG-1"},"network":"NW-1",`+
		`"type":%q,"role":"peer","configuration":{"client":%q,"archive":%t},`+
		`"details":{"mode":"full","auth_username":"user","auth_password":%q,"auth_key":%q},`+
		`"created_at":%q,"creator":{"id":"UR-1","email":"dev@example.com","first_name":"Dev","last_name":"Eloper"}}`,
		n.id, n.name, n.kind, n.client, n.archive, nodePassword, n.key(), n.created))
}

// nodesAPI serves v2's and v1's node lists, 2 a page with production-shaped
// `next` links, v1 in the reverse order, and each node by id.
type nodesAPI struct {
	*fakeAPI
	mu        sync.Mutex
	paths     []string
	v1Missing map[string]bool // nodes v1 doesn't have
	v1Status  int             // v1 answers every request with this, when set
	v1Hang    bool            // v1 answers nothing until the request is cancelled
	v2Hang    bool            // v2 answers nothing until the request is cancelled
}

// waitFor waits until a request to a path with prefix has arrived, so the read
// it belongs to is in flight.
func (api *nodesAPI) waitFor(prefix string) {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		api.mu.Lock()
		arrived := slices.ContainsFunc(api.paths, func(p string) bool { return strings.HasPrefix(p, prefix) })
		api.mu.Unlock()
		if arrived {
			return
		}
	}
}

func hang(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

func newNodesAPI(t *testing.T) *nodesAPI {
	t.Helper()
	api := &nodesAPI{v1Missing: map[string]bool{}}
	var srv *fakeAPI
	srv = newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.paths = append(api.paths, r.URL.Path)
		v1Status, v1Hang, v2Hang := api.v1Status, api.v1Hang, api.v2Hang
		api.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+goodKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		switch {
		case strings.HasPrefix(path, "/v1/") && v1Hang:
			hang(r)
			return
		case strings.HasPrefix(path, "/v2/") && v2Hang:
			hang(r)
			return
		case strings.HasPrefix(path, "/v2/") && v1Hang:
			api.waitFor("/v1/") // v2 answers once v1's read is in flight
		case strings.HasPrefix(path, "/v1/") && v2Hang:
			api.waitFor("/v2/")
		}
		if strings.HasPrefix(path, "/v1/") && v1Status != 0 {
			w.WriteHeader(v1Status)
			_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"v1 says no"}}`))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		switch path {
		case "/v2/nodes/":
			rows := []any{}
			for _, n := range testNodes {
				rows = append(rows, n.v2())
			}
			writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, r.URL.Query())
			return
		case "/v1/nodes/":
			rows := []any{}
			for i := len(testNodes) - 1; i >= 0; i-- {
				if api.inV1(testNodes[i].id) {
					rows = append(rows, testNodes[i].v1())
				}
			}
			writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, r.URL.Query())
			return
		}
		for _, n := range testNodes {
			switch path {
			case "/v2/nodes/" + n.id + "/":
				_, _ = w.Write(n.v2())
				return
			case "/v1/nodes/" + n.id + "/":
				if api.inV1(n.id) {
					_, _ = w.Write(n.v1())
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Node matches the given query."}}`))
	})
	api.fakeAPI = srv
	return api
}

// set changes the fake API under its lock: a request from the command before
// may still be in the handler.
func (api *nodesAPI) set(change func(api *nodesAPI)) {
	api.mu.Lock()
	defer api.mu.Unlock()
	change(api)
}

func (api *nodesAPI) inV1(id string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	return !api.v1Missing[id]
}

func nodesHarness(t *testing.T, api *nodesAPI) *harness {
	t.Helper()
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	return h
}

func items(t *testing.T, out string) []map[string]any {
	t.Helper()
	var env struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	return env.Items
}

func assertNoCredentials(t *testing.T, out string, msgAndArgs ...any) {
	t.Helper()
	for _, key := range nodeKeys[1:] {
		assert.NotContains(t, out, key, msgAndArgs...)
	}
	assert.NotContains(t, out, nodePassword, msgAndArgs...)
}

func TestNodesList_JoinsV2AndV1(t *testing.T) {
	api := newNodesAPI(t)

	res := nodesHarness(t, api).run("nodes", "list")

	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.err)
	ids, hasMore := list(t, res.out)
	assert.Equal(t, []string{"ND-1", "ND-2", "ND-3"}, ids, "v2's order")
	assert.False(t, hasMore)
	assert.True(t, strings.HasPrefix(res.out, `{"schema":"chainstack/v1","items":[{"id":"ND-1","name":"eth-main","status":"running",`+
		`"project":"PR-1","protocol":"ethereum","network":"ethereum-mainnet","blockchain":"BC-1","cloud":"CC-0016",`+
		`"region":"global1","provider":"chainstack_global","type":"global","role":"peer","archive":false,"client":"geth",`+
		`"created_at":"2026-03-01T00:00:00Z","creator":{"id":"UR-1","kind":"console"},"api_namespaces":["eth"],`+
		`"https_endpoint":"https://nd-1.p2pify.com/****","wss_endpoint":"wss://ws-nd-1.p2pify.com/****","grpc_x_token":"****",`+
		`"auth_username":"user","auth_password":"****","auth_key":"****"}`), res.out)
	node2 := items(t, res.out)[1]
	assert.Equal(t, "dedicated", node2["type"], "joined by id, not position")
	assert.Equal(t, true, node2["archive"])
	assertNoCredentials(t, res.out)
	api.mu.Lock()
	defer api.mu.Unlock()
	assert.Contains(t, api.paths, "/v1/nodes/")
	for _, p := range api.paths {
		assert.False(t, strings.HasPrefix(p, "/api/"), "never the internal route the links point at")
	}
}

func TestNodesList_MasksCredentialsInEveryFormat(t *testing.T) {
	api := newNodesAPI(t)
	api.set(func(api *nodesAPI) { api.v1Missing["ND-3"] = true }) // its token is known only by the URL rule
	h := nodesHarness(t, api)

	for _, args := range [][]string{
		{"-o", "json"},
		{"--json"},
		{"-o", "yaml"},
		{"-o", "table", "--wide"},
		{"-o", "markdown", "--wide"},
		{"-o", "json", "--fields", "https_endpoint,wss_endpoint,grpc_x_token,auth_key,auth_password"},
		{"-o", "table", "--fields", "https_endpoint,grpc_x_token,auth_key"},
	} {
		res := h.run(append([]string{"nodes", "list"}, args...)...)
		require.Equal(t, 0, res.code, "%v: %s", args, res.err)
		assertNoCredentials(t, res.out, args)
		masked := "****"
		if slices.Contains(args, "markdown") {
			masked = `\*\*\*\*` // renders as ****
		}
		assert.Contains(t, res.out, masked, args)

		shown := h.run(append([]string{"nodes", "list", "--show-credentials"}, args...)...)
		require.Equal(t, 0, shown.code, "%v: %s", args, shown.err)
		for _, key := range nodeKeys[1:] {
			assert.Contains(t, shown.out, key, "--show-credentials %v", args)
		}
	}
}

func TestNodesList_Table(t *testing.T) {
	h := nodesHarness(t, newNodesAPI(t))

	res := h.run("nodes", "list", "-o", "table")
	require.Equal(t, 0, res.code, res.err)
	lines := strings.Split(res.out, "\n")
	assert.Equal(t, []string{"ID", "NAME", "STATUS", "NETWORK", "REGION", "PROVIDER"}, strings.Fields(lines[0]))
	assert.Equal(t, []string{"ND-1", "eth-main", "running", "ethereum-mainnet", "global1", "chainstack_global"}, strings.Fields(lines[1]))

	res = h.run("nodes", "list", "-o", "table", "--wide")
	require.Equal(t, 0, res.code, res.err)
	lines = strings.Split(res.out, "\n")
	assertInOrder(t, lines[0], "ID", "NAME", "STATUS", "NETWORK", "REGION", "PROVIDER", "TYPE", "PROJECT",
		"CLIENT", "ARCHIVE", "CREATED", "HTTPS ENDPOINT")
	assert.NotContains(t, lines[0], "ROLE", "peer on every node: not worth a column")
	assertInOrder(t, lines[2], "ND-2", "dedicated", "PR-2", "agave", "yes", "2025-05-06", "https://nd-2.p2pify.com/****")
}

func TestNodesList_Filters(t *testing.T) {
	h := nodesHarness(t, newNodesAPI(t))

	for _, tc := range []struct {
		args []string
		ids  []string
	}{
		{[]string{"--name", "ETH"}, []string{"ND-1", "ND-3"}},
		{[]string{"--status", "Stopped"}, []string{"ND-2"}},
		{[]string{"--protocol", "ethereum"}, []string{"ND-1", "ND-3"}},
		{[]string{"--network", "ethereum-mainnet"}, []string{"ND-1"}},
		{[]string{"--network", "ethereum"}, nil},
		{[]string{"--project", "pr-1"}, []string{"ND-1", "ND-3"}},
		{[]string{"--cloud", "CC-0025"}, []string{"ND-2"}},
		{[]string{"--provider", "chainstack_global"}, []string{"ND-1", "ND-3"}},
		{[]string{"--region", "ash1"}, []string{"ND-2"}},
		{[]string{"--type", "dedicated"}, []string{"ND-2"}},
		{[]string{"--type", "global"}, []string{"ND-1", "ND-3"}},
		{[]string{"--type", "GLOBAL"}, []string{"ND-1", "ND-3"}},
		{[]string{"--archive", "TRUE"}, []string{"ND-2"}},
		{[]string{"--archive", "false"}, []string{"ND-1", "ND-3"}},
		{[]string{"--protocol", "ethereum", "--status", "running", "--name", "sepolia"}, []string{"ND-3"}},
		{[]string{"--order-by", "name"}, []string{"ND-1", "ND-3", "ND-2"}},
		{[]string{"--order-by", "-name"}, []string{"ND-2", "ND-3", "ND-1"}},
		{[]string{"--order-by", "created_at"}, []string{"ND-2", "ND-1", "ND-3"}}, // ND-3 is half a second after ND-1
		{[]string{"--order-by", "-created_at"}, []string{"ND-3", "ND-1", "ND-2"}},
	} {
		res := h.run(append([]string{"nodes", "list"}, tc.args...)...)
		require.Equal(t, 0, res.code, "%v: %s", tc.args, res.err)
		ids, hasMore := list(t, res.out)
		assert.Equal(t, tc.ids, ids, tc.args)
		assert.False(t, hasMore, tc.args)
	}

	res := h.run("nodes", "list", "--protocol", "ethereum", "--limit", "1")
	require.Equal(t, 0, res.code, res.err)
	ids, hasMore := list(t, res.out)
	assert.Equal(t, []string{"ND-1"}, ids, "filters first, then --limit")
	assert.True(t, hasMore)

	res = h.run("nodes", "list", "--order-by", "-created_at", "--limit", "2")
	ids, _ = list(t, res.out)
	assert.Equal(t, []string{"ND-3", "ND-1"}, ids, "sorted, then --limit")

	for _, args := range [][]string{{"--archive", "yes"}, {"--order-by", "status"}, {"--limit", "-1"}, {"--type", "shared"}} {
		res := h.run(append([]string{"nodes", "list"}, args...)...)
		assert.Equal(t, 1, res.code, args)
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"], args)
		assert.Empty(t, res.out, args)
	}
}

func TestNodesList_ANodeV1DoesntHave(t *testing.T) {
	api := newNodesAPI(t)
	api.set(func(api *nodesAPI) { api.v1Missing["ND-3"] = true })

	res := nodesHarness(t, api).run("nodes", "list", "--order-by", "created_at")

	require.Equal(t, 0, res.code, res.err)
	ids, _ := list(t, res.out)
	assert.Equal(t, []string{"ND-2", "ND-1", "ND-3"}, ids, "a node without created_at sorts last")
	node3 := items(t, res.out)[2]
	for _, field := range []string{"type", "role", "archive", "client", "created_at", "creator", "auth_username", "auth_password", "auth_key"} {
		assert.Contains(t, node3, field)
		assert.Nil(t, node3[field], field)
	}
	assert.Equal(t, "https://nd-3.p2pify.com/****", node3["https_endpoint"], "the URL rule masks the token")
	lines := strings.Split(strings.TrimSpace(res.err), "\n")
	require.Len(t, lines, 1, "one notice for the command")
	warning := decode(t, lines[0])["warning"].(map[string]any)
	assert.Contains(t, warning["message"], "1 of 3 nodes aren't in v1's list")
}

func TestNodesList_V1Errors(t *testing.T) {
	api := newNodesAPI(t)
	api.set(func(api *nodesAPI) { api.v1Status = http.StatusInternalServerError })

	res := nodesHarness(t, api).run("nodes", "list")

	assert.Equal(t, 2, res.code, "a v1 error fails the list")
	assert.Empty(t, res.out)
	assert.Equal(t, "server_error", errorOf(t, res.err)["code"])

	api.set(func(api *nodesAPI) { api.v1Status = http.StatusNotFound }) // v1 gone: its fields are null
	res = nodesHarness(t, api).run("nodes", "list")
	require.Equal(t, 0, res.code, res.err)
	assert.Len(t, items(t, res.out), 3)
	assert.Nil(t, items(t, res.out)[0]["type"])
	lines := strings.Split(strings.TrimSpace(res.err), "\n")
	require.Len(t, lines, 1, "one warning")
	warning := decode(t, lines[0])["warning"].(map[string]any)["message"]
	assert.Contains(t, warning, "v1's node list answered 404")
	assert.NotContains(t, warning, "run the command again", "running it again won't help")
}

func TestNodes_TheReadNoLongerNeededIsntLoggedAsAFailure(t *testing.T) {
	// v1 fails while v2's read is in flight (list), and v2 fails while v1's
	// is (get): the read cancelled isn't a "no response" line under --verbose.
	for _, tc := range []struct {
		name  string
		setup func(api *nodesAPI)
		args  []string
		code  int
	}{
		{"list", func(api *nodesAPI) { api.v1Status, api.v2Hang = http.StatusInternalServerError, true }, []string{"nodes", "list"}, 2},
		{"get", func(api *nodesAPI) { api.v1Hang = true }, []string{"nodes", "get", "ND-404"}, 1},
	} {
		api := newNodesAPI(t)
		api.set(tc.setup)

		res := nodesHarness(t, api).run(append(tc.args, "--verbose")...)

		assert.Equal(t, tc.code, res.code, tc.name)
		var logged []any
		for _, line := range strings.Split(strings.TrimSpace(res.err), "\n") {
			if request, ok := decode(t, line)["request"].(map[string]any); ok {
				logged = append(logged, request["status"])
			}
		}
		assert.NotEmpty(t, logged, tc.name)
		assert.NotContains(t, logged, nil, "%s: no request logged without a status", tc.name)
		api.mu.Lock()
		assert.Len(t, slices.DeleteFunc(slices.Clone(api.paths), func(p string) bool { return strings.HasPrefix(p, "/api/") }), 2,
			"%s: both reads were in flight", tc.name)
		api.mu.Unlock()
	}
}

func TestNodesGet(t *testing.T) {
	api := newNodesAPI(t)
	h := nodesHarness(t, api)

	res := h.run("node", "get", "ND-2")
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "chainstack/v1", got["schema"])
	assert.Equal(t, "solana-mainnet", got["network"])
	assert.Equal(t, "dedicated", got["type"])
	assert.Equal(t, "https://nd-2.p2pify.com/****", got["https_endpoint"])
	assertNoCredentials(t, res.out)
	assert.Empty(t, res.err)

	res = h.run("nodes", "get", "ND-2", "--show-credentials", "--fields", "auth_key,https_endpoint")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","auth_key":"`+nodeKeys[2]+`","https_endpoint":"https://nd-2.p2pify.com/`+nodeKeys[2]+`"}`, res.out)

	res = h.run("nodes", "get", "ND-2", "-o", "table")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, "HTTPS ENDPOINT")
	assert.Contains(t, res.out, "AUTH KEY")
	assert.Regexp(t, `(?m)^CREATOR +console$`, res.out, "who made it, without the person's email")
	assert.NotContains(t, res.out, "ROLE", "peer on every node")
	assertNoCredentials(t, res.out)
	res = h.run("nodes", "get", "ND-2", "-o", "table", "--fields", "role")
	assert.Equal(t, "ROLE  peer\n", res.out, "--fields still shows it")

	res = h.run("nodes", "get", "ND-404")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "not_found", errObj["code"])
	assert.Equal(t, "node ND-404 wasn't found in this organization", errObj["message"])
	assert.Equal(t, "Run `chainstack nodes list` for the organization's node ids.", errObj["hint"])

	api.set(func(api *nodesAPI) { api.v1Missing["ND-3"] = true })
	res = h.run("nodes", "get", "ND-3")
	require.Equal(t, 0, res.code, res.err)
	assert.Nil(t, decode(t, res.out)["auth_key"])
	assert.NotContains(t, res.out, nodeKeys[3])
	assert.Contains(t, res.err, "v1 doesn't have this node")

	api.set(func(api *nodesAPI) { api.v1Status = http.StatusBadGateway })
	res = h.run("nodes", "get", "ND-1")
	assert.Equal(t, 2, res.code)
	assert.Empty(t, res.out)
}

func TestNodesGet_V2sErrorDoesntWaitForV1(t *testing.T) {
	api := newNodesAPI(t)
	api.set(func(api *nodesAPI) { api.v1Hang = true })

	start := time.Now()
	res := nodesHarness(t, api).run("nodes", "get", "ND-404")

	assert.Less(t, time.Since(start), 5*time.Second, "v1's read is cancelled")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])
}

func TestJSONFlag(t *testing.T) {
	h := nodesHarness(t, newNodesAPI(t))
	h.outTTY, h.errTTY = true, true

	res := h.run("nodes", "get", "ND-1", "--json")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "ND-1", decode(t, res.out)["id"], "JSON in a terminal")

	res = h.run("--json", "-o", "json", "nodes", "get", "ND-1")
	require.Equal(t, 0, res.code, res.err)

	res = h.run("--json", "-o", "yaml", "nodes", "get", "ND-1")
	assert.Equal(t, 1, res.code)
	assert.Empty(t, res.out)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"], "the error is JSON too")

	res = h.run("--json", "nope")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"], "an early error honours --json")

	h.env["CHAINSTACK_OUTPUT"] = "table"
	for _, args := range [][]string{{"--json", "--json=false", "nope"}, {"-o", "json", "-o", "table", "nope"}} {
		res = h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.False(t, strings.HasPrefix(res.err, "{"), "the last flag wins: %v gives a text error, not %s", args, res.err)
	}
}

func TestListHelpNamesTheFields(t *testing.T) {
	h := newHarness(t, "")
	for cmd, field := range map[string]string{
		"nodes":              "https_endpoint",
		"projects":           "networks",
		"deployment-options": "features",
		"access-rules":       "node_id",
	} {
		res := h.run(cmd, "list", "--help")
		require.Equal(t, 0, res.code, cmd)
		assert.Contains(t, res.out, "Fields: ", cmd)
		assert.Contains(t, res.out, field, cmd)
	}
}

func TestNodesList_ReadsOnlyWhatTheOutputNeeds(t *testing.T) {
	api := newNodesAPI(t)
	h := nodesHarness(t, api)
	run := func(args ...string) (result, []string) {
		api.set(func(api *nodesAPI) { api.paths = nil })
		res := h.run(append([]string{"nodes", "list"}, args...)...)
		require.Equal(t, 0, res.code, "%v: %s", args, res.err)
		api.mu.Lock()
		defer api.mu.Unlock()
		return res, slices.Clone(api.paths)
	}

	// --limit, no --order-by, no v1 field: one page of v2, nothing from v1
	res, paths := run("--limit", "1", "--fields", "id")
	ids, hasMore := list(t, res.out)
	assert.Equal(t, []string{"ND-1"}, ids)
	assert.True(t, hasMore)
	assert.Equal(t, []string{"/v2/nodes/"}, paths, "page 1 holds the match and one more")

	// No --limit, no v1 field: every page of v2, still nothing from v1
	_, paths = run("--fields", "id,name,network")
	assert.Equal(t, []string{"/v2/nodes/", "/v2/nodes/"}, paths)

	// A table without --wide shows no v1 field
	_, paths = run("--limit", "1", "-o", "table")
	assert.NotContains(t, strings.Join(paths, " "), "/v1/")

	// An endpoint shown masked reads v1, for the node's own credentials; shown
	// in full it doesn't need to
	_, paths = run("--limit", "1", "--fields", "id,https_endpoint")
	assert.Contains(t, paths, "/v1/nodes/ND-1/")
	_, paths = run("--limit", "1", "--fields", "id,https_endpoint", "--show-credentials")
	assert.NotContains(t, strings.Join(paths, " "), "/v1/")

	// --limit with every field: v1 for just those nodes, one by one
	res, paths = run("--limit", "1")
	assert.Equal(t, []string{"/v2/nodes/", "/v1/nodes/ND-1/"}, paths)
	assert.Equal(t, "global", items(t, res.out)[0]["type"], "v1's fields are there")

	// A filter only v1 can answer, or a sort, reads everything, as before
	for _, args := range [][]string{{"--limit", "1", "--type", "dedicated"}, {"--limit", "1", "--order-by", "name"}} {
		_, paths = run(args...)
		assert.Contains(t, paths, "/v1/nodes/", args)
		assert.Equal(t, 2, strings.Count(strings.Join(paths, " "), "/v2/nodes/"), "every v2 page: %v", args)
	}
}

func TestNodesList_EarlyStopKeepsTheV1Notice(t *testing.T) {
	api := newNodesAPI(t)
	api.set(func(api *nodesAPI) { api.v1Missing["ND-1"] = true })

	res := nodesHarness(t, api).run("nodes", "list", "--limit", "1")

	require.Equal(t, 0, res.code, res.err)
	assert.Nil(t, items(t, res.out)[0]["type"])
	assert.Contains(t, decode(t, res.err)["warning"].(map[string]any)["message"], "1 of 1 nodes aren't in v1's list")
}

func TestNodesList_AnUnreadableNodeFailsEveryPath(t *testing.T) {
	// A node whose details aren't an object: the full read and the early stop
	// both fail on it, as the API sent something the CLI can't read — not a
	// network failure, and never a list without it.
	srv := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/nodes/" {
			_, _ = w.Write([]byte(`{"count":2,"next":null,"results":[{"id":"ND-1","name":"bad","details":[]},{"id":"ND-2","name":"ok"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"count":0,"next":null,"results":[]}`))
	})
	h := newHarness(t, srv.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	for _, args := range [][]string{{"--fields", "id"}, {"--fields", "id", "--limit", "1"}} {
		res := h.run(append([]string{"nodes", "list"}, args...)...)
		assert.Equal(t, 2, res.code, args)
		assert.Empty(t, res.out, args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "server_error", errObj["code"], args)
		assert.Equal(t, "the Chainstack API sent a response the CLI can't read", errObj["message"], args)
	}
}
