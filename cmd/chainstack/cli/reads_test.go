package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testProject is a v2 project as the API sends it, fields in the API's order;
// consortium projects carry members, public ones don't.
type testProject struct {
	name, kind string
	raw        json.RawMessage
}

func project(i int, kind string) testProject {
	members := ""
	if kind == "consortium" {
		members = `"members":2,`
	}
	name := fmt.Sprintf("project-%d", i)
	return testProject{name: name, kind: kind, raw: json.RawMessage(fmt.Sprintf(
		`{"id":"PR-%d","name":"%s","description":"","type":"%s",%s"networks":%d,`+
			`"creator":{"id":"UR-1","email":"dev@example.com","first_name":"Dev","last_name":"Eloper"},"created_at":"2026-10-%02dT09:30:00.000000Z"}`,
		i, name, kind, members, i, i+1))}
}

// testRule is a v2 access rule as the API sends it, fields in the API's order.
type testRule struct {
	kind, status string
	raw          json.RawMessage
}

func rule(i int, kind, value, status string) testRule {
	return testRule{kind: kind, status: status, raw: json.RawMessage(fmt.Sprintf(
		`{"id":"NAR-%d","node_id":"ND-GLOBAL","type":"%s","value":"%s","status":"%s",`+
			`"created_at":"2026-10-%02dT09:30:00Z","updated_at":"2026-10-%02dT09:45:00Z"}`,
		i, kind, value, status, i, i))}
}

// assertInOrder checks that each part appears after the one before it.
func assertInOrder(t *testing.T, s string, parts ...string) {
	t.Helper()
	last := -1
	for _, part := range parts {
		i := strings.Index(s, part)
		assert.Greater(t, i, last, "%s out of order in %s", part, s)
		last = i
	}
}

// readsAPI is a fake Platform API shaped like production: 2 rows a page, and
// `next` links on the internal route, which answers 404 like production.
type readsAPI struct {
	*fakeAPI
	mu    sync.Mutex
	paths []string
	query []string
}

func newReadsAPI(t *testing.T) *readsAPI {
	t.Helper()
	api := &readsAPI{}
	projects := []testProject{project(0, "public"), project(1, "public"), project(2, "consortium"), project(3, "public"), project(4, "public")}
	rules := []testRule{
		rule(1, "ip", "203.0.113.10", "activated"),
		rule(2, "origin", "*.example.com", "deactivated"),
		rule(3, "ip", "198.51.100.7", "activated"),
	}
	options := `{"options":[
		{"blockchain":"BC-000-000-008","cloud":"CC-0016","region":"global1","provider":"chainstack_global","protocol":"ethereum","network":"ethereum-mainnet","features":["full","archive","debug_trace"]},
		{"blockchain":"BC-264-711-131","cloud":"CC-0025","region":"ash1","provider":"chainstack_managed","protocol":"ethereum","network":"ethereum-mainnet","features":["full"]},
		{"blockchain":"BC-000-000-017","cloud":"CC-0016","region":"global1","provider":"chainstack_global","protocol":"ethereum","network":"ethereum-sepolia-testnet","features":[]},
		{"blockchain":"BC-000-000-015","cloud":"CC-0016","region":"global1","provider":"chainstack_global","protocol":"solana","network":"solana-mainnet","features":["full"],"new_field":"kept"}]}`

	var srv *fakeAPI
	srv = newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.paths = append(api.paths, r.URL.Path)
		api.query = append(api.query, r.URL.RawQuery)
		api.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+goodKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"authentication_failed","message":"Invalid API key."}}`))
			return
		}
		q := r.URL.Query()
		switch path := r.URL.Path; {
		case path == "/v2/projects/":
			if ob := q.Get("order_by"); ob != "" && strings.TrimPrefix(ob, "-") != "name" && strings.TrimPrefix(ob, "-") != "created_at" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"invalid","message":"Validation error.","fields":{"order_by":["Select a valid choice. ` + ob + ` is not one of the available choices."]}}}`))
				return
			}
			rows := []any{}
			for _, p := range projects {
				if strings.Contains(p.name, strings.ToLower(q.Get("name"))) && (q.Get("type") == "" || p.kind == q.Get("type")) {
					rows = append(rows, p.raw)
				}
			}
			offset, _ := strconv.Atoi(q.Get("offset"))
			writePage(w, srv.URL, path, rows, offset, "offset", offset+2, q)
		case path == "/v2/projects/PR-2/":
			_, _ = w.Write(projects[2].raw)
		case path == "/v2/deployment-options/":
			_, _ = w.Write([]byte(options))
		case path == "/v2/nodes/ND-GLOBAL/access-rules/":
			page, _ := strconv.Atoi(q.Get("page"))
			page = max(page, 1)
			rows := []any{}
			for _, r := range rules {
				if (q.Get("type") == "" || r.kind == q.Get("type")) && (q.Get("status") == "" || r.status == q.Get("status")) {
					rows = append(rows, r.raw)
				}
			}
			writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, q)
		case path == "/v2/nodes/ND-EMPTY/access-rules/":
			writePage(w, srv.URL, path, []any{}, 0, "page", 2, q)
		case path == "/v2/nodes/ND-OFF/access-rules/":
			writePage(w, srv.URL, path, []any{rules[1].raw}, 0, "page", 2, q)
		case path == "/v2/nodes/ND-GLOBAL/access-rules/NAR-1/":
			_, _ = w.Write(rules[0].raw)
		case path == "/v2/nodes/ND-REGIONAL/access-rules/":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"permission_denied","message":"Node Access Rules feature is not available for this node."}}`))
		case strings.HasPrefix(path, "/api/core/public/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<!doctype html><title>Not Found</title>"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Project matches the given query."}}`))
		}
	})
	api.fakeAPI = srv
	return api
}

// writePage writes rows[from:from+2] with a production-shaped `next` link that
// keeps the filters.
func writePage(w http.ResponseWriter, base, path string, rows []any, from int, key string, nextValue int, q map[string][]string) {
	to := min(from+2, len(rows))
	from = min(from, to)
	var next any
	if to < len(rows) {
		params := make([]string, 0, len(q)+1)
		for k, v := range q {
			if k != key {
				params = append(params, k+"="+v[0])
			}
		}
		params = append(params, fmt.Sprintf("%s=%d", key, nextValue))
		next = base + "/api/core/public" + path + "?" + strings.Join(params, "&")
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"count": len(rows), "next": next, "previous": nil, "results": rows[from:to]})
}

func (api *readsAPI) internalRouteHits() int {
	api.mu.Lock()
	defer api.mu.Unlock()
	n := 0
	for _, p := range api.paths {
		if strings.HasPrefix(p, "/api/") {
			n++
		}
	}
	return n
}

func readsHarness(t *testing.T, api *readsAPI) *harness {
	t.Helper()
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	return h
}

// list decodes a list envelope and returns its item ids.
func list(t *testing.T, out string) (ids []string, hasMore bool) {
	t.Helper()
	var env struct {
		Schema  string           `json:"schema"`
		Items   []map[string]any `json:"items"`
		HasMore bool             `json:"has_more"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	require.Equal(t, "chainstack/v1", env.Schema)
	for _, item := range env.Items {
		ids = append(ids, fmt.Sprint(item["id"]))
	}
	return ids, env.HasMore
}

func TestProjectsList_ReturnsEveryProjectPastBrokenNextLinks(t *testing.T) {
	api := newReadsAPI(t)

	res := readsHarness(t, api).run("projects", "list")

	require.Equal(t, 0, res.code, res.err)
	assert.True(t, strings.HasPrefix(res.out, `{"schema":"chainstack/v1","items":[{"id":"PR-0","name":"project-0",`), res.out)
	ids, hasMore := list(t, res.out)
	assert.Equal(t, []string{"PR-0", "PR-1", "PR-2", "PR-3", "PR-4"}, ids)
	assert.False(t, hasMore)
	assert.Equal(t, 0, api.internalRouteHits(), "never requests the internal route the links point at")
	assert.Empty(t, res.err)
}

func TestProjectsList_Limit(t *testing.T) {
	api := newReadsAPI(t)
	h := readsHarness(t, api)

	for _, tc := range []struct {
		limit   string
		ids     []string
		hasMore bool
	}{
		{"1", []string{"PR-0"}, true},
		{"2", []string{"PR-0", "PR-1"}, true},
		{"3", []string{"PR-0", "PR-1", "PR-2"}, true},
		{"5", []string{"PR-0", "PR-1", "PR-2", "PR-3", "PR-4"}, false},
		{"0", []string{"PR-0", "PR-1", "PR-2", "PR-3", "PR-4"}, false},
	} {
		res := h.run("projects", "list", "--limit", tc.limit)
		require.Equal(t, 0, res.code, res.err)
		ids, hasMore := list(t, res.out)
		assert.Equal(t, tc.ids, ids, "--limit %s", tc.limit)
		assert.Equal(t, tc.hasMore, hasMore, "--limit %s", tc.limit)
	}

	res := h.run("projects", "list", "--limit", "-1")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
}

func TestProjectsList_FiltersGoToTheAPIOnEveryPage(t *testing.T) {
	api := newReadsAPI(t)

	res := readsHarness(t, api).run("projects", "list", "--name", "PROJECT", "--order-by", "-created_at")

	require.Equal(t, 0, res.code, res.err)
	require.NotEmpty(t, api.query)
	for _, q := range api.query {
		assert.Contains(t, q, "name=PROJECT")
		assert.Contains(t, q, "order_by=-created_at")
		assert.NotContains(t, q, "type=")
	}

	res = readsHarness(t, api).run("projects", "list", "--type", "public")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["message"], "unknown flag")
}

func TestProjectsList_TheAPIValidatesFilters(t *testing.T) {
	res := readsHarness(t, newReadsAPI(t)).run("projects", "list", "--order-by", "bogus")

	assert.Equal(t, 1, res.code)
	assert.Empty(t, res.out)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "invalid", errObj["code"])
	assert.Contains(t, fmt.Sprint(errObj["fields"]), "bogus is not one of the available choices")
}

func TestProjectsList_Formats(t *testing.T) {
	api := newReadsAPI(t)
	h := readsHarness(t, api)

	h.outTTY = true
	res := h.run("projects", "list", "--limit", "3")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, ""+
		"ID    NAME       NETWORKS  CREATED\n"+
		"PR-0  project-0  0         2026-10-01\n"+
		"PR-1  project-1  1         2026-10-02\n"+
		"PR-2  project-2  2         2026-10-03\n", res.out, "no TYPE: every project anyone can create is the same kind")
	assert.Contains(t, res.err, "More projects exist; drop --limit to see them all.")

	res = h.run("projects", "list", "--limit", "3", "--wide")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, "CREATED     DESCRIPTION  CREATOR\n", "no MEMBERS: only an old kind of project has them")
	assert.Contains(t, res.out, "2026-10-01  -            console\n")

	res = h.run("projects", "list", "-o", "markdown", "--fields", "id,members", "--limit", "3")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "| id | members |\n|---|---|\n| PR-0 | - |\n| PR-1 | - |\n| PR-2 | 2 |\n", res.out)

	h.outTTY = false
	res = h.run("projects", "list", "-o", "yaml", "--fields", "name", "--limit", "1")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "schema: chainstack/v1\nitems:\n- name: project-0\nhas_more: true\n", res.out)
}

func TestProjectsList_Fields(t *testing.T) {
	h := readsHarness(t, newReadsAPI(t))

	res := h.run("projects", "list", "--fields", "id,members", "--limit", "3")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","items":[{"id":"PR-0","members":null},{"id":"PR-1","members":null},{"id":"PR-2","members":2}],"has_more":true}`, res.out)
	assertInOrder(t, res.out, `"schema"`, `"items"`, `{"id":"PR-0","members":null}`, `"has_more"`)

	res = h.run("projects", "list", "--fields", "nope")
	assert.Equal(t, 1, res.code)
	assert.Empty(t, res.out)
	assert.Contains(t, errorOf(t, res.err)["hint"], "id, name, description, type, networks, creator, created_at, members")

	res = h.run("projects", "list", "--name", "no-such-project", "--fields", "nope")
	require.Equal(t, 0, res.code, "an empty list has nothing to check --fields against")
	assert.JSONEq(t, `{"schema":"chainstack/v1","items":[],"has_more":false}`, res.out)

	h.outTTY = true
	res = h.run("projects", "list", "--name", "no-such-project")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.out)
	assert.Contains(t, res.err, "No projects found.")
}

func TestProjectsGet(t *testing.T) {
	h := readsHarness(t, newReadsAPI(t))

	res := h.run("projects", "get", "PR-2")
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "chainstack/v1", got["schema"])
	assert.Equal(t, "PR-2", got["id"])
	assert.InDelta(t, 2, got["members"], 0)

	h.outTTY = true
	res = h.run("project", "get", "PR-2")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, "CREATOR      console\n")
	assert.Contains(t, res.out, "CREATED      2026-10-03\n")

	h.outTTY = false
	res = h.run("projects", "get", "PR-404")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "not_found", errObj["code"])
	assert.Equal(t, "project PR-404 wasn't found in this organization", errObj["message"])
	assert.Contains(t, errObj["hint"], "chainstack projects list")

	res = h.run("projects", "get")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
}

func TestDeploymentOptionsList(t *testing.T) {
	h := readsHarness(t, newReadsAPI(t))

	res := h.run("deployment-options", "list")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"features":[]`, "an empty features list passes through")
	assert.Contains(t, res.out, `"new_field":"kept"`, "fields the CLI doesn't know pass through")

	res = h.run("deploy-options", "list", "--network", "ETHEREUM-MAINNET", "--fields", "blockchain,cloud")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","items":[{"blockchain":"BC-000-000-008","cloud":"CC-0016"}],"has_more":false}`, res.out,
		"only the Global Node option: the CC-0025 row is another kind of node")

	res = h.run("deployment-options", "list", "--protocol", "ethereum", "--cloud", "cc-0016", "--fields", "network")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"items":[{"network":"ethereum-mainnet"},{"network":"ethereum-sepolia-testnet"}]`)

	res = h.run("deployment-options", "list", "--protocol", "ethereum", "--limit", "1", "--fields", "network")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `"has_more":true`)

	h.outTTY = true
	res = h.run("deployment-options", "list", "--network", "solana-mainnet")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, ""+
		"PROTOCOL  NETWORK         INCLUDED\n"+
		"solana    solana-mainnet  full\n", res.out, "what people choose by; the ids are in --wide")

	res = h.run("deployment-options", "list", "--network", "solana-mainnet", "--wide")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, ""+
		"PROTOCOL  NETWORK         INCLUDED  CLOUD    REGION   PROVIDER           BLOCKCHAIN\n"+
		"solana    solana-mainnet  full      CC-0016  global1  chainstack_global  BC-000-000-015\n", res.out)
}

func TestAccessRules(t *testing.T) {
	api := newReadsAPI(t)
	h := readsHarness(t, api)

	t.Run("list pages by page number, past broken next links", func(t *testing.T) {
		res := h.run("access-rules", "list", "ND-GLOBAL")
		require.Equal(t, 0, res.code, res.err)
		ids, hasMore := list(t, res.out)
		assert.Equal(t, []string{"NAR-1", "NAR-2", "NAR-3"}, ids)
		assert.False(t, hasMore)
		assert.Equal(t, 0, api.internalRouteHits())
	})

	t.Run("filters", func(t *testing.T) {
		res := h.run("access-rule", "list", "ND-GLOBAL", "--type", "ip", "--status", "activated")
		require.Equal(t, 0, res.code, res.err)
		ids, _ := list(t, res.out)
		assert.Equal(t, []string{"NAR-1", "NAR-3"}, ids)
	})

	t.Run("a table", func(t *testing.T) {
		tty := readsHarness(t, api)
		tty.outTTY = true
		res := tty.run("access-rules", "list", "ND-GLOBAL", "--limit", "1")
		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "ID     TYPE  VALUE         STATUS     CREATED\nNAR-1  ip    203.0.113.10  activated  2026-10-01\n", res.out)
	})

	t.Run("a table says what no rules, or no active ones, mean", func(t *testing.T) {
		tty := readsHarness(t, api)
		tty.outTTY = true
		tty.errTTY = true

		res := tty.run("access-rules", "list", "ND-EMPTY")
		require.Equal(t, 0, res.code, res.err)
		assert.Empty(t, res.out)
		assert.Contains(t, res.err, "No access rules on ND-EMPTY: its endpoints accept requests from any IP address and origin.")

		res = tty.run("access-rules", "list", "ND-OFF")
		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.out, "deactivated")
		assert.Contains(t, res.err, "None of these rules is active, so the endpoints accept requests from any IP address and origin.")

		res = tty.run("access-rules", "list", "ND-GLOBAL")
		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "accept requests from any", "a node with an active rule")

		res = tty.run("access-rules", "list", "ND-GLOBAL", "--status", "deactivated")
		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "accept requests from any", "a filtered list doesn't show every rule")

		res = h.run("access-rules", "list", "ND-EMPTY")
		require.Equal(t, 0, res.code, res.err)
		assert.JSONEq(t, `{"schema":"chainstack/v1","items":[],"has_more":false}`, res.out)
		assert.Empty(t, res.err, "JSON says it all")
	})

	t.Run("a node without access rules", func(t *testing.T) {
		res := h.run("access-rules", "list", "ND-REGIONAL")
		assert.Equal(t, 1, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "permission_denied", errObj["code"])
		assert.Equal(t, "Node Access Rules feature is not available for this node.", errObj["message"])
		assert.Equal(t, "Access rules are available only on Global Nodes, and the organization's plan must include them.", errObj["hint"])
	})

	t.Run("get", func(t *testing.T) {
		res := h.run("access-rules", "get", "ND-GLOBAL", "NAR-1", "--fields", "value,status")
		require.Equal(t, 0, res.code, res.err)
		assert.JSONEq(t, `{"schema":"chainstack/v1","value":"203.0.113.10","status":"activated"}`, res.out)
		assertInOrder(t, res.out, `"schema"`, `"value"`, `"status"`)

		res = h.run("access-rules", "get", "ND-GLOBAL", "NAR-404")
		assert.Equal(t, 1, res.code)
		assert.Equal(t, "access rule NAR-404 on node ND-GLOBAL wasn't found in this organization", errorOf(t, res.err)["message"])
		assert.Contains(t, errorOf(t, res.err)["hint"], "chainstack access-rules list ND-GLOBAL")

		res = h.run("access-rules", "get", "ND-GLOBAL")
		assert.Equal(t, 1, res.code)
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
	})
}

func TestReads_NeverPrintAPartialList(t *testing.T) {
	cases := map[string]struct {
		handler  func(base string) http.HandlerFunc
		wantCode string
	}{
		"a next link that doesn't advance": {
			handler: func(base string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprintf(w, `{"next":"%s/api/core/public/v2/projects/?offset=2","results":[{"id":"PR-0"}]}`, base)
				}
			},
			wantCode: "incomplete_list",
		},
		"a 500 on page 2": {
			handler: func(base string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("offset") != "" {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					_, _ = fmt.Fprintf(w, `{"next":"%s/api/core/public/v2/projects/?offset=2","results":[{"id":"PR-0"}]}`, base)
				}
			},
			wantCode: "server_error",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var handler http.HandlerFunc
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r) }))
			defer srv.Close()
			handler = tc.handler(srv.URL)
			h := newHarness(t, srv.URL)
			h.env["CHAINSTACK_API_KEY"] = goodKey

			res := h.run("projects", "list")

			assert.Equal(t, 2, res.code)
			assert.Empty(t, res.out)
			errObj := errorOf(t, res.err)
			assert.Equal(t, tc.wantCode, errObj["code"])
			if tc.wantCode == "incomplete_list" {
				assert.Contains(t, errObj["message"], `(next: "`+srv.URL+`/api/core/public/v2/projects/?offset=2")`,
					"the link that stopped paging is in the message")
			}
		})
	}
}

func TestReads_RetryOnceWhenRateLimited(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	retryAfter := "0"
	api := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 || retryAfter == "always" {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"Request was throttled."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"next":null,"results":[{"id":"PR-0"}]}`))
	})
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	res := h.run("projects", "list", "--verbose")

	require.Equal(t, 0, res.code, res.err)
	ids, _ := list(t, res.out)
	assert.Equal(t, []string{"PR-0"}, ids)
	lines := strings.Split(strings.TrimSuffix(res.err, "\n"), "\n")
	require.Len(t, lines, 3, res.err)
	assert.Contains(t, lines[0], `{"request":{"method":"GET","path":"/v2/projects/","status":429`)
	assert.JSONEq(t, `{"warning":{"message":"The Chainstack API is limiting requests (HTTP 429); retrying once in 0s."}}`, lines[1])
	assert.Contains(t, lines[2], `"status":200`)

	retryAfter = "always"
	res = h.run("projects", "list")
	assert.Equal(t, 2, res.code)
	assert.Empty(t, res.out)
	assert.Equal(t, "throttled", errorOf(t, strings.Split(strings.TrimSuffix(res.err, "\n"), "\n")[1])["code"],
		"a second 429 is the error")
}

func TestReads_CommandGroups(t *testing.T) {
	h := newHarness(t, "")
	for _, group := range []string{"projects", "deployment-options", "access-rules"} {
		res := h.run(group)
		assert.Equal(t, 0, res.code, group)
		assert.Contains(t, res.out, "list", group)

		res = h.run(group, "nope")
		assert.Equal(t, 1, res.code, group)
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"], group)
	}

	res := h.run("projects", "list")
	assert.Equal(t, 4, res.code, "a read needs a key")
	assert.Equal(t, "not_authenticated", errorOf(t, res.err)["code"])
}

func TestReads_WarnWhenRowsDontMatchTheCount(t *testing.T) {
	// The list shrank between pages: page 1 counted 4, page 2 is missing a row.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") == "2" {
			_, _ = w.Write([]byte(`{"count":4,"next":null,"results":[{"id":"PR-3"}]}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"count":4,"next":"%s/api/core/public/v2/projects/?limit=2&offset=2","results":[{"id":"PR-0"},{"id":"PR-1"}]}`, srv.URL)
	}))
	defer srv.Close()
	h := newHarness(t, srv.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	res := h.run("projects", "list")

	require.Equal(t, 0, res.code, "a list can change between pages, so it isn't an error")
	ids, _ := list(t, res.out)
	assert.Equal(t, []string{"PR-0", "PR-1", "PR-3"}, ids)
	assert.JSONEq(t, `{"warning":{"message":"Got 3 rows, but the API counted 4: the list may have changed while it was read. Run the command again to check."}}`, res.err)

	h.outTTY = true
	res = h.run("projects", "list")
	require.Equal(t, 0, res.code)
	assert.Contains(t, res.err, "! Got 3 rows, but the API counted 4")
}

func TestReads_DuplicatesAreDroppedAndCounted(t *testing.T) {
	cases := []struct {
		name      string
		count     int
		wantWarn  string
		wantClean bool
	}{
		// A row moved onto page 2 by a change while the list was read: the ids
		// add up to the count once the copy is dropped, so there's nothing to say.
		{name: "a moved row", count: 3, wantClean: true},
		// Page 2 repeated a row and lost one: the warning says what was dropped.
		{name: "a repeated row", count: 4, wantWarn: "Got 3 rows (duplicates dropped: 1), but the API counted 4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("offset") == "2" {
					_, _ = fmt.Fprintf(w, `{"count":%d,"next":null,"results":[{"id":"PR-1"},{"id":"PR-2"}]}`, tc.count)
					return
				}
				_, _ = fmt.Fprintf(w, `{"count":%d,"next":"%s/api/core/public/v2/projects/?limit=2&offset=2","results":[{"id":"PR-0"},{"id":"PR-1"}]}`, tc.count, srv.URL)
			}))
			defer srv.Close()
			h := newHarness(t, srv.URL)
			h.env["CHAINSTACK_API_KEY"] = goodKey

			res := h.run("projects", "list")

			require.Equal(t, 0, res.code)
			ids, _ := list(t, res.out)
			assert.Equal(t, []string{"PR-0", "PR-1", "PR-2"}, ids, "no id twice; the first copy wins")
			if tc.wantClean {
				assert.Empty(t, res.err)
			} else {
				assert.Contains(t, res.err, tc.wantWarn)
			}

			// --limit 3 reaches the end of the list too: same rows, nothing left out.
			res = h.run("projects", "list", "--limit", "3")
			require.Equal(t, 0, res.code)
			ids, hasMore := list(t, res.out)
			assert.Equal(t, []string{"PR-0", "PR-1", "PR-2"}, ids)
			assert.False(t, hasMore)
			if !tc.wantClean {
				assert.Contains(t, res.err, tc.wantWarn)
			}
		})
	}
}

func TestReads_TablesDontPassControlCharactersToTheTerminal(t *testing.T) {
	// An org member names a project to clear the screen, retitle the window,
	// ring the bell and overwrite the row when a colleague lists projects.
	encoded, err := json.Marshal("prod\x1b[2J\x1b]0;pwned\a\rFAKE")
	require.NoError(t, err)
	name := string(encoded)
	api := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/organization/":
			_, _ = fmt.Fprintf(w, `{"id":"RG-1","name":%s}`, name)
		default:
			_, _ = fmt.Fprintf(w, `{"count":1,"next":null,"results":[{"id":"PR-1","name":%s,"type":"public","networks":1,"created_at":"2026-10-01T09:30:00Z"}]}`, name)
		}
	})
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	h.outTTY = true

	for _, args := range [][]string{
		{"projects", "list"},
		{"projects", "list", "-o", "markdown"},
		{"auth", "status"},
	} {
		res := h.run(args...)
		require.Equal(t, 0, res.code, res.err)
		for _, c := range []string{"\x1b", "\a", "\r"} {
			assert.NotContains(t, res.out, c, "%v", args)
		}
		want := `prod\x1b[2J\x1b]0;pwned\x07 FAKE`
		if slices.Contains(args, "markdown") {
			want = `prod\\x1b\[2J\\x1b\]0;pwned\\x07 FAKE` // renders as the table shows it
		}
		assert.Contains(t, res.out, want, "%v: shown escaped", args)
	}

	h.outTTY = false
	res := h.run("projects", "list", "--fields", "name")
	require.Equal(t, 0, res.code, res.err)
	ids, _ := list(t, res.out)
	assert.Len(t, ids, 1)
	assert.Contains(t, res.out, `"name":"prod\u001b[2J\u001b]0;pwned\u0007\rFAKE"`, "JSON keeps the value, escaped")
}

func TestReads_AnUnreadableResponseIsAServerError(t *testing.T) {
	api := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"PR-1","name":`)) // cut short
	})
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	for _, args := range [][]string{{"projects", "get", "PR-1"}, {"auth", "status"}} {
		res := h.run(args...)
		assert.Equal(t, 2, res.code, args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "server_error", errObj["code"], args)
		assert.NotContains(t, errObj["hint"], "network", "%v: the API answered", args)
	}
}

func TestProjects_TypeAndMembersOnlyWhenAskedFor(t *testing.T) {
	api := newReadsAPI(t)
	tty := readsHarness(t, api)
	tty.outTTY = true

	res := tty.run("projects", "get", "PR-2")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.out, "TYPE")
	assert.NotContains(t, res.out, "MEMBERS")
	assert.Contains(t, res.out, "NAME")

	res = tty.run("projects", "get", "PR-2", "--fields", "name,type")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, "TYPE", "--fields names it")

	res = readsHarness(t, api).run("projects", "get", "PR-2")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, decode(t, res.out), "type", "JSON passes the API's project through")
}
