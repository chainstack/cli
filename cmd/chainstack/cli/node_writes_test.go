package cli_test

import (
	"cmp"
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

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

const (
	failEmptyObject   = "empty-object"
	failCutAfterApply = "cut-after-apply" // the node is made, and the 201's JSON is cut short
	failCutNotListed  = "cut-not-listed"  // a 201 with JSON cut short, and the node doesn't show in lists yet
)

const writeKey = "w1w1w1w1w1w1w1w1w1w1w1w1w1w1w1w1" // a created node's key, in its endpoints

// nodeWritesAPI is a fake Platform API for node writes: project PR-1, one
// offered pair (BC-1 on CC-0016), and nodes kept in memory.
type nodeWritesAPI struct {
	*fakeAPI
	mu         sync.Mutex
	nodes      []map[string]any
	nextID     int
	requests   []string            // "METHOD path" of every request
	statuses   map[string][]string // statuses a node's v2 GETs return in turn; the last repeats
	v1Lags     bool                // v1 doesn't have nodes created here
	failWrite  string              // failDrop, failDropAfterApply, fail500AfterApply, failEmptyObject, "429" or ""
	throttle   int                 // GETs of a created node answer 429 this many times first
	retryAfter string              // with them, this Retry-After; "0" when empty
	pollFail   int                 // a created node's GETs answer this status, after the first, when set
	bodies     []map[string]string
	dupGlobal  bool              // the catalog has a second Global option for the Sepolia network
	creators   map[string]string // a node's creator in v1: "person" or "none"; otherwise an API key's user
	appearIn   int               // after failDropThenAppear, the node list that shows the node: 2 is the second
	// appearElsewhere makes the node that appears one with the name on another network
	appearElsewhere bool
	// appearUnknown makes it one the list gives no network, blockchain or cloud for
	appearUnknown bool
	// appearWithUnknown makes a matching node appear next to such a one
	appearWithUnknown bool
	listsFail         bool // once a write is sent, node lists answer 503
	wrote             bool
}

func newNodeWritesAPI(t *testing.T) *nodeWritesAPI {
	t.Helper()
	t.Cleanup(cli.SetNodeWaitInterval(5 * time.Millisecond))
	t.Cleanup(cli.SetCreateSettle(50*time.Millisecond, 5*time.Millisecond))
	api := &nodeWritesAPI{nextID: 1, statuses: map[string][]string{}}
	var srv *fakeAPI
	srv = newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		path := r.URL.Path
		api.requests = append(api.requests, r.Method+" "+path)
		if r.Method != http.MethodGet {
			api.wrote = true
			switch api.failWrite {
			case failDrop:
				drop(w)
				return
			case failDropThenAppear: // the API holds the create, then makes it
				api.appearIn = 2
				drop(w)
				return
			case failCutNotListed:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"ND-`))
				return
			case "429":
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"Request was throttled."}}`))
				return
			}
		}
		id := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, nodesPath), "/v1/nodes/"), "/")
		i := slices.IndexFunc(api.nodes, func(n map[string]any) bool { return n["id"] == id })
		switch {
		case strings.EqualFold(path, "/v2/projects/PR-1/"): // the API takes ids in any case
			_, _ = w.Write([]byte(`{"id":"PR-1","name":"ci"}`))
		case path == "/v2/deployment-options/":
			options := []string{
				`{"blockchain":"BC-1","cloud":"CC-0016","region":"global1","provider":"chainstack_global","protocol":"ethereum","network":"ethereum-sepolia-testnet","features":[]}`,
				`{"blockchain":"BC-2","cloud":"CC-0017","region":"global2","provider":"chainstack_partner","protocol":"linea","network":"linea-mainnet","features":[]}`,
				`{"blockchain":"BC-3","cloud":"CC-0025","region":"ash1","provider":"chainstack_managed","protocol":"ethereum","network":"ethereum-mainnet","features":[]}`,
			}
			if api.dupGlobal {
				options = append(options, `{"blockchain":"BC-9","cloud":"CC-0099","region":"global9","provider":"chainstack_global","protocol":"ethereum","network":"ethereum-sepolia-testnet","features":[]}`)
			}
			_, _ = w.Write([]byte(`{"options":[` + strings.Join(options, ",") + `]}`))
		case r.Method == http.MethodGet && path == nodesPath && api.listsFail && api.wrote:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Service unavailable."}}`))
		case r.Method == http.MethodGet && path == nodesPath:
			if api.appearIn > 0 {
				api.appearIn--
				switch {
				case api.appearIn != 0:
				case api.appearElsewhere:
					api.appendNodeOn("eth-ci", "linea-mainnet", "BC-2", "CC-0017")
				case api.appearUnknown:
					api.appendNodeOn("eth-ci", "", "", "")
				case api.appearWithUnknown:
					api.appendNode("eth-ci")
					api.appendNodeOn("eth-ci", "", "", "")
				default:
					api.appendNode("eth-ci")
				}
			}
			rows := []any{}
			for _, n := range api.nodes {
				rows = append(rows, n)
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(page, 1)
			writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, r.URL.Query())
		case r.Method == http.MethodPost && path == nodesPath:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			api.bodies = append(api.bodies, body)
			node := map[string]any{
				"id": fmt.Sprintf("ND-%d", api.nextID), "name": body["name"], "network": "ethereum-sepolia-testnet",
				"protocol": "ethereum", "project": body["project"], "cloud": body["cloud"], "region": "global1",
				"provider": "chainstack_global", "status": "pending",
				"details":    map[string]any{"https_endpoint": fmt.Sprintf("https://nd-%d.p2pify.com/%s", api.nextID, writeKey)},
				"blockchain": body["blockchain"],
			}
			api.nextID++
			api.nodes = append(api.nodes, node)
			switch api.failWrite {
			case failDropAfterApply:
				drop(w)
				return
			case fail500AfterApply:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Internal server error."}}`))
				return
			case failEmptyObject:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{}`))
				return
			case failCutAfterApply:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"ND-1","na`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(node)
		case i < 0:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Node matches the given query."}}`))
		case strings.HasPrefix(path, "/v1/"):
			if api.v1Lags {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Node matches the given query."}}`))
				return
			}
			creator := `{"id":"UR-9","email":"0a1b2c3d@api-user.chainstack.com","first_name":"ci","last_name":"","organization":"RG-1"}`
			switch api.creators[id] {
			case "person":
				creator = `{"id":"UR-1","email":"dev@example.com","first_name":"Dev","last_name":"Eloper","organization":"RG-1"}`
			case "none":
				creator = "null"
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"type":"shared","role":"peer","configuration":{"client":"geth","archive":false},`+
				`"details":{"auth_username":"user","auth_password":"p4ssw0rd-value","auth_key":%q},"created_at":"2026-10-20T00:00:00Z","creator":%s}`,
				id, writeKey, creator)
		case r.Method == http.MethodGet:
			if api.throttle > 0 {
				api.throttle--
				w.Header().Set("Retry-After", cmp.Or(api.retryAfter, "0"))
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if api.pollFail != 0 && slices.Contains(api.requests[:len(api.requests)-1], r.Method+" "+path) {
				w.WriteHeader(api.pollFail)
				_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Internal server error."}}`))
				return
			}
			if s := api.statuses[id]; len(s) > 0 {
				api.nodes[i]["status"] = s[0]
				if len(s) > 1 {
					api.statuses[id] = s[1:]
				}
			}
			_ = json.NewEncoder(w).Encode(api.nodes[i])
		case r.Method == http.MethodPatch:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			api.nodes[i]["name"] = body["name"]
			if api.failWrite == failEmptyObject {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_ = json.NewEncoder(w).Encode(api.nodes[i])
		case r.Method == http.MethodDelete:
			api.nodes = slices.Delete(api.nodes, i, i+1)
			w.WriteHeader(http.StatusNoContent)
		}
	})
	api.fakeAPI = srv
	return api
}

func (api *nodeWritesAPI) set(change func(api *nodeWritesAPI)) {
	api.mu.Lock()
	defer api.mu.Unlock()
	change(api)
}

// writes are the non-GET requests the API got.
func (api *nodeWritesAPI) writes() []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	var out []string
	for _, r := range api.requests {
		if !strings.HasPrefix(r, "GET ") {
			out = append(out, r)
		}
	}
	return out
}

func (api *nodeWritesAPI) listed() bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	return slices.Contains(api.requests, "GET /v2/nodes/")
}

func (api *nodeWritesAPI) count() int {
	api.mu.Lock()
	defer api.mu.Unlock()
	return len(api.nodes)
}

var createArgs = []string{"nodes", "create", "--name", "eth-ci", "--project", "PR-1", "--network", "ethereum-sepolia-testnet"}

func create(extra ...string) []string { return append(slices.Clone(createArgs), extra...) }

func TestNodesCreate(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run(create()...)

	require.Equal(t, 0, res.code, res.err)
	assert.True(t, strings.HasPrefix(res.out, `{"schema":"chainstack/v1","id":"ND-1","name":"eth-ci","status":"pending",`+
		`"project":"PR-1","protocol":"ethereum","network":"ethereum-sepolia-testnet","blockchain":"BC-1","cloud":"CC-0016",`+
		`"region":"global1","provider":"chainstack_global","type":"global","role":"peer","archive":false,"client":"geth",`), res.out)
	got := decode(t, res.out)
	assert.Equal(t, "https://nd-1.p2pify.com/****", got["https_endpoint"], "masked, as nodes get is")
	assert.Equal(t, "****", got["auth_key"])
	assert.NotContains(t, res.out, writeKey)
	assert.Equal(t, []string{"POST /v2/nodes/"}, api.writes())

	res = h.run(create("--name", "eth-ci-2", "--show-credentials", "--fields", "https_endpoint,auth_key")...)
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","https_endpoint":"https://nd-2.p2pify.com/`+writeKey+`","auth_key":"`+writeKey+`"}`, res.out,
		"an agent gets a usable endpoint straight from create")
}

func TestNodesCreate_Checks(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run("nodes", "create", "--name", "x")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "--project, --network required", errObj["message"])
	assert.Equal(t, "Pass --project with an id from `chainstack projects list` and "+
		"--network with a network from `chainstack deployment-options list`.", errObj["hint"])

	res = h.run("nodes", "create", "--project", "PR-1", "--network", "ethereum-mainnet")
	assert.Equal(t, 1, res.code)
	errObj = errorOf(t, res.err)
	assert.Equal(t, "--name required", errObj["message"])
	assert.Equal(t, "Pass --name with a name for the node.", errObj["hint"], "the hint names only what's missing")

	res = h.run(create("--project", "PR-404")...)
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])

	res = h.run("nodes", "create", "--name", "x", "--project", "PR-1", "--network", "ethereum-mainnet")
	assert.Equal(t, 1, res.code)
	errObj = errorOf(t, res.err)
	assert.Equal(t, "invalid", errObj["code"])
	assert.Equal(t, "ethereum-mainnet isn't offered on Global Nodes", errObj["message"])
	assert.Contains(t, errObj["hint"], "chainstack deployment-options list")

	require.Equal(t, 0, h.run(create()...).code)
	res = h.run(create()...)
	assert.Equal(t, 1, res.code, "a node in the project has the name")
	errObj = errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, "ND-1", errObj["resource_id"])
	assert.Contains(t, errObj["hint"], "--allow-duplicate")

	res = h.run(create("--project", "PR-1", "--name", "eth-ci-other")...)
	require.Equal(t, 0, res.code, "names are compared whole: %s", res.err)

	assert.Equal(t, []string{"POST /v2/nodes/", "POST /v2/nodes/"}, api.writes(), "nothing sent when a check fails")
}

func TestNodesCreate_AllowDuplicateSkipsTheList(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)
	api.set(func(api *nodeWritesAPI) { api.requests = nil })

	res := h.run(create("--allow-duplicate")...)

	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "ND-2", decode(t, res.out)["id"])
	assert.False(t, api.listed(), "the duplicate check reads every node; --allow-duplicate skips it")
	assert.Equal(t, 2, api.count())
}

func TestNodesCreate_DryRun(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run(create("--dry-run")...)
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"POST","path":"/v2/nodes/","body":{"name":"eth-ci","project":"PR-1","blockchain":"BC-1","cloud":"CC-0016"}},
		"checks":[
			{"name":"project_exists","result":"pass","detail":"PR-1 is \"ci\""},
			{"name":"offered","result":"pass","detail":"ethereum-sepolia-testnet on Global Nodes: BC-1 on CC-0016, global1"},
			{"name":"duplicate","result":"pass","detail":"no node in PR-1 is named \"eth-ci\""},
			{"name":"default_add_ons","result":"info","detail":"the node gets the platform's default add-ons; see https://docs.chainstack.com/docs/add-ons"}]}`, res.out)

	res = h.run("nodes", "create", "--name", "x", "--project", "PR-1", "--network", "ethereum-mainnet", "--dry-run")
	assert.Equal(t, 1, res.code, "the exit code create would have had")
	assert.Contains(t, res.out, `"name":"offered","result":"fail"`)
	assert.Empty(t, api.writes())
}

func TestNodesCreate_Unconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		extra      []string
		candidate  any
	}{
		{"dropped after the node was made", failDropAfterApply, nil, "ND-1"},
		{"a 500 after the node was made", fail500AfterApply, nil, "ND-1"},
		{"dropped before it was made", failDrop, nil, nil},
		{"with --allow-duplicate, nothing to tell new from old", failDropAfterApply, []string{"--allow-duplicate"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newNodeWritesAPI(t)
			api.set(func(api *nodeWritesAPI) { api.failWrite = tc.fail })

			res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create(tc.extra...)...)

			assert.Equal(t, 2, res.code)
			assert.Empty(t, res.out, "never reported as created")
			errObj := errorOf(t, res.err)
			assert.Equal(t, "unknown", errObj["outcome"])
			assert.Equal(t, tc.candidate, errObj["resource_id"])
			assert.NotContains(t, errObj["hint"], "Run the command again")
			assert.LessOrEqual(t, api.count(), 1, "never a second node")
		})
	}
}

func TestNodesCreate_Wait(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) {
			api.statuses["ND-1"] = []string{"pending", "pending", "running"}
			api.throttle = 2 // and a 429 while polling is waited out
		})

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait")...)

		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "running", decode(t, res.out)["status"])
	})
	t.Run("failed", func(t *testing.T) {
		api := newNodeWritesAPI(t)
		api.set(func(api *nodeWritesAPI) { api.statuses["ND-1"] = []string{"pending", "failed"} })

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait", "--timeout", "5s")...)

		assert.Equal(t, 1, res.code, "failed, not waited out")
		assert.Empty(t, res.out)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "node_failed", errObj["code"])
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Contains(t, errObj["hint"], "chainstack nodes delete ND-1")
	})
	t.Run("timeout", func(t *testing.T) {
		api := newNodeWritesAPI(t)

		res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait", "--timeout", "50ms")...)

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "timeout", errObj["code"])
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Contains(t, errObj["hint"], "chainstack nodes get ND-1")
	})
}

func TestNodesCreate_V1DoesntHaveTheNodeYet(t *testing.T) {
	api := newNodeWritesAPI(t)
	api.set(func(api *nodeWritesAPI) { api.v1Lags = true })

	res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create()...)

	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Nil(t, got["type"])
	assert.Nil(t, got["auth_key"])
	assert.Equal(t, "https://nd-1.p2pify.com/****", got["https_endpoint"], "the URL rule masks the token v1 didn't name")
	assert.Contains(t, res.err, "v1 doesn't have the node yet")
}

func TestNodesUpdate(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	res := h.run("nodes", "update", "ND-1", "--name", "  eth-prod  ")
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "eth-prod", got["name"], "trimmed")
	assert.Equal(t, "global", got["type"], "the whole Node, v1's fields too, its type in the docs' words")
	assert.NotContains(t, res.out, writeKey)

	res = h.run("nodes", "update", "ND-1", "--name", "x", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"PATCH","path":"/v2/nodes/ND-1/","body":{"name":"x"}},
		"checks":[{"name":"node_exists","result":"pass","detail":"ND-1 is \"eth-prod\""},
			{"name":"duplicate","result":"pass","detail":"no other node in PR-1 is named \"x\""}]}`, res.out)

	// A name another node in the project has is refused, unless --allow-duplicate
	require.Equal(t, 0, h.run(create("--name", "other")...).code)
	res = h.run("nodes", "update", "ND-1", "--name", "other")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, `another node in PR-1 is already named "other": ND-2`, errObj["message"])
	assert.Equal(t, "ND-2", errObj["resource_id"])
	res = h.run("nodes", "update", "ND-1", "--name", "eth-prod")
	require.Equal(t, 0, res.code, "its own name isn't a clash: %s", res.err)
	res = h.run("nodes", "update", "ND-1", "--name", "other", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	require.Equal(t, 0, h.run("nodes", "update", "ND-1", "--name", "eth-prod", "--allow-duplicate").code)

	res = h.run("nodes", "update", "ND-404", "--name", "x")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "Run `chainstack nodes list` for the organization's node ids.", errorOf(t, res.err)["hint"])

	api.set(func(api *nodeWritesAPI) { api.nodes[0]["project"] = "" })
	res = h.run("nodes", "update", "ND-1", "--name", "other")
	require.Equal(t, 0, res.code, "with no project to check, the rename goes ahead: %s", res.err)
	assert.Contains(t, res.err, `Node ND-1's project couldn't be read, so whether another node in it is named \"other\" wasn't checked.`)
	api.set(func(api *nodeWritesAPI) { api.nodes[0]["project"] = "PR-1" })
	require.Equal(t, 0, h.run("nodes", "update", "ND-1", "--name", "eth-prod", "--allow-duplicate").code)

	res = h.run("nodes", "update", "ND-1")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"])

	api.set(func(api *nodeWritesAPI) { api.failWrite = failDrop })
	res = h.run("nodes", "update", "ND-1", "--name", "y")
	assert.Equal(t, 2, res.code)
	errObj = errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "ND-1", errObj["resource_id"])
}

func TestNodesDelete(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	res := h.run("nodes", "delete", "ND-1")
	assert.Equal(t, 1, res.code, "outside a terminal, a delete needs --yes")
	assert.Equal(t, "Pass --yes to confirm.", errorOf(t, res.err)["hint"])

	h.inTTY, h.errTTY = true, true
	h.stdin = "\n"
	res = h.run("node", "rm", "ND-1")
	assert.Equal(t, 1, res.code, "Enter means no")
	assert.Contains(t, res.err, `Delete node ND-1 ("eth-ci")? It stops, and its endpoints stop answering. [y/N]`)
	h.inTTY, h.errTTY = false, false

	res = h.run("nodes", "delete", "ND-404", "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.out, `"name":"node_exists","result":"fail"`)

	res = h.run("nodes", "delete", "ND-1", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","deleted":{"kind":"Node","id":"ND-1"}}`, res.out)
	assert.Zero(t, api.count())

	assert.Equal(t, []string{"POST /v2/nodes/", "DELETE /v2/nodes/ND-1/"}, api.writes(), "nothing sent unless confirmed")
}

func TestNodeWrites_FieldsAreCheckedBeforeSending(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run(create("--fields", "id,bogus")...)
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["message"], "unknown field in --fields (entry 2)")
	assert.Empty(t, api.writes())

	res = h.run(create("--fields", "id,wss_endpoint")...)
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","id":"ND-1","wss_endpoint":null}`, res.out,
		"a details key this node lacks is null, not a failure after the create")
}

func (api *nodeWritesAPI) gets(path string) int {
	api.mu.Lock()
	defer api.mu.Unlock()
	n := 0
	for _, r := range api.requests {
		if r == "GET "+path {
			n++
		}
	}
	return n
}

func TestNodeWrites_AnAnswerWithNoID(t *testing.T) {
	// The API applied the write but its answer names no node: never shown as
	// a node with a null id, and never "run it again".
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	api.set(func(api *nodeWritesAPI) { api.failWrite = failEmptyObject })

	res := h.run(create()...)
	assert.Equal(t, 2, res.code)
	assert.Empty(t, res.out)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "ND-1", errObj["resource_id"], "the one node with the name")

	res = h.run("nodes", "update", "ND-1", "--name", "renamed")
	assert.Equal(t, 2, res.code)
	assert.Equal(t, "ND-1", errorOf(t, res.err)["resource_id"], "its own id, not one from the answer")
}

func TestNodesCreate_WaitUsesTheWholeTimeout(t *testing.T) {
	// A poll every 200ms, a 50ms timeout: it waits the 50ms and polls again,
	// rather than giving up because another 200ms wouldn't fit.
	api := newNodeWritesAPI(t)
	defer cli.SetNodeWaitInterval(200 * time.Millisecond)()

	start := time.Now()
	res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait", "--timeout", "50ms")...)

	assert.Equal(t, 2, res.code)
	assert.Equal(t, "timeout", errorOf(t, res.err)["code"])
	assert.Equal(t, 2, api.gets("/v2/nodes/ND-1/"), "a poll at the start and one at the deadline")
	assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
}

func TestNodesCreate_WaitIsBoundedByItsTimeout(t *testing.T) {
	// A 429 asking for 30 seconds can't hold the wait past its 300ms timeout.
	api := newNodeWritesAPI(t)
	api.set(func(api *nodeWritesAPI) { api.throttle, api.retryAfter = 10, "30" })

	start := time.Now()
	res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait", "--timeout", "300ms")...)

	assert.Equal(t, 2, res.code)
	lines := strings.Split(strings.TrimSpace(res.err), "\n")
	errObj := errorOf(t, lines[len(lines)-1])
	assert.Equal(t, "timeout", errObj["code"])
	assert.Equal(t, "ND-1", errObj["resource_id"])
	assert.Less(t, time.Since(start), 5*time.Second, "the timeout and a second's grace, not the 30s asked for")
}

func TestNodesCreate_WaitPollFails(t *testing.T) {
	api := newNodeWritesAPI(t)
	api.set(func(api *nodeWritesAPI) { api.pollFail = http.StatusInternalServerError })

	res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait")...)

	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "ND-1", errObj["resource_id"])
	assert.Contains(t, errObj["message"], "node ND-1 exists, but reading its status failed")
	assert.Contains(t, errObj["hint"], "chainstack nodes get ND-1")
}

func TestNodeWrites_IDsNamesAndCase(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run(create("--network", "Ethereum-Sepolia-Testnet")...)
	require.Equal(t, 0, res.code, res.err)
	api.mu.Lock()
	assert.Equal(t, "BC-1", api.bodies[0]["blockchain"], "the network in any case, the ids as deployment-options has them")
	assert.Equal(t, "CC-0016", api.bodies[0]["cloud"])
	api.mu.Unlock()

	for _, args := range [][]string{
		{"nodes", "delete", "..", "--yes"},
		{"nodes", "update", ".", "--name", "x"},
		{"nodes", "create", "--name", "x", "--project", "..", "--network", "ethereum-sepolia-testnet"},
		{"projects", "delete", "..", "--yes"},
	} {
		res = h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.Contains(t, errorOf(t, res.err)["message"], "has characters an id doesn't have", args)
	}

	token := strings.Repeat("t9", 16)
	res = h.run(create("--name", "https://x.io/"+token)...)
	require.Equal(t, 0, res.code, res.err)
	res = h.run("nodes", "delete", "ND-2", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.out, token, "a node's name is masked as reads mask it")
	h.inTTY, h.errTTY, h.stdin = true, true, "n\n"
	res = h.run("nodes", "delete", "ND-2")
	assert.NotContains(t, res.err, token)
	assert.Contains(t, res.err, "https://x.io/****")
}

func TestNodesCreate_Network(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	net := func(network string, extra ...string) []string {
		return append([]string{"nodes", "create", "--name", "n-" + network, "--project", "PR-1", "--network", network}, extra...)
	}

	res := h.run(net("Ethereum-Sepolia-Testnet")...)
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "BC-1", decode(t, res.out)["blockchain"])

	res = h.run(net("linea-mainnet")...)
	require.Equal(t, 0, res.code, "a partner Global network: %s", res.err)
	api.mu.Lock()
	assert.Equal(t, "BC-1", api.bodies[0]["blockchain"])
	assert.Equal(t, "CC-0016", api.bodies[0]["cloud"])
	assert.Equal(t, "BC-2", api.bodies[1]["blockchain"])
	assert.Equal(t, "CC-0017", api.bodies[1]["cloud"])
	api.mu.Unlock()

	res = h.run(net("ethereum-sepolia-testnet", "--name", "plan", "--dry-run")...)
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"body":{"name":"plan","project":"PR-1","blockchain":"BC-1","cloud":"CC-0016"}`)
	assert.Contains(t, res.out, `{"name":"offered","result":"pass","detail":"ethereum-sepolia-testnet on Global Nodes: BC-1 on CC-0016, global1"}`)

	res = h.run(net("ethereum-mainnet")...)
	assert.Equal(t, 1, res.code, "a network offered only on another kind of node")
	errObj := errorOf(t, res.err)
	assert.Equal(t, "ethereum-mainnet isn't offered on Global Nodes", errObj["message"])
	assert.Equal(t, "Run `chainstack deployment-options list` for the networks your plan offers on Global Nodes.", errObj["hint"])

	res = h.run("nodes", "create", "--name", "x", "--project", "PR-1", "--network", "ethereum-mainnet", "--blockchain", "BC-3", "--cloud", "CC-0025")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["message"], "unknown flag", "no way to name another kind of node's option")

	res = h.run(net("nope")...)
	assert.Equal(t, 1, res.code)
	assert.Equal(t, `deployment-options doesn't offer a network named "nope" to the organization`, errorOf(t, res.err)["message"])

	api.set(func(api *nodeWritesAPI) { api.dupGlobal = true })
	res = h.run(net("ethereum-sepolia-testnet", "--name", "ambiguous")...)
	assert.Equal(t, 1, res.code, "two Global options: refused, not guessed")
	errObj = errorOf(t, res.err)
	assert.Equal(t, "ethereum-sepolia-testnet has 2 Global Node options: BC-1 on CC-0016 (global1), BC-9 on CC-0099 (global9)",
		errObj["message"])
	assert.Contains(t, errObj["hint"], "report this to Chainstack support")
	assert.Equal(t, []string{"POST /v2/nodes/", "POST /v2/nodes/"}, api.writes(), "nothing sent unless the network resolves")
}

func TestNodeWrites_PaddedIDs(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run("nodes", "create", "--name", "x", "--project", " PR-1 ", "--network", " ethereum-sepolia-testnet ")
	require.Equal(t, 0, res.code, "ids are trimmed, as typed ones often aren't: %s", res.err)
	res = h.run("nodes", "update", " ND-1 ", "--name", "y")
	require.Equal(t, 0, res.code, res.err)
	res = h.run("nodes", "delete", " ND-1 ", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, []string{"POST /v2/nodes/", "PATCH /v2/nodes/ND-1/", "DELETE /v2/nodes/ND-1/"}, api.writes())
}

func TestNodesCreate_WaitReportsARealErrorAtTheDeadline(t *testing.T) {
	// The poll at the deadline gets a 500: that's the answer, not a timeout.
	api := newNodeWritesAPI(t)
	defer cli.SetNodeWaitInterval(200 * time.Millisecond)()
	api.set(func(api *nodeWritesAPI) { api.pollFail = http.StatusInternalServerError })

	res := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI}).run(create("--wait", "--timeout", "50ms")...)

	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "server_error", errObj["code"])
	assert.Contains(t, errObj["message"], "reading its status failed")
}

func TestNodeWrites_ProjectIDInAnyCase(t *testing.T) {
	// The API takes a project id in any case; nodes name it as the API has it.
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	res := h.run(create("--project", "pr-1")...)
	assert.Equal(t, 1, res.code, "the same project, so the same name is a duplicate")
	assert.Equal(t, "duplicate", errorOf(t, res.err)["code"])

	res = h.run(create("--project", "pr-1", "--name", "eth-ci-2", "--dry-run")...)
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"body":{"name":"eth-ci-2","project":"PR-1",`, "the id as the API has it")
	assert.Contains(t, res.out, `{"name":"project_exists","result":"pass","detail":"PR-1 is \"ci\""}`)

	// A node whose project another client stored in lowercase is still the project's.
	api.set(func(api *nodeWritesAPI) {
		api.nodes = append(api.nodes, map[string]any{"id": "ND-9", "name": "lower", "project": "pr-1", "status": "running"})
	})
	res = h.run(create("--name", "lower")...)
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "ND-9", errorOf(t, res.err)["resource_id"])

	res = h.run("projects", "delete", "pr-1", "--dry-run")
	assert.Equal(t, 1, res.code, "the project has nodes, whatever the id's case")
	assert.Contains(t, res.out, `"name":"project_empty","result":"fail"`)
	assert.Contains(t, res.out, `"path":"/v2/projects/PR-1/"`)
	assert.Equal(t, []string{"POST /v2/nodes/"}, api.writes())

	api.set(func(api *nodeWritesAPI) { api.nodes = api.nodes[len(api.nodes)-1:] }) // only ND-9, stored as pr-1
	res = h.run("projects", "delete", "PR-1", "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.out, `the project still has nodes: ND-9 (\"lower\")`)
}
