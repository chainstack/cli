package cli_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

const (
	failDrop           = "drop"
	failDropAfterApply = "drop-after-apply"
	failDropThenAppear = "drop-then-appear"
	failEmpty          = "empty"
	fail500AfterApply  = "500-after-apply"
	projectsPath       = "/v2/projects/"
	nodesPath          = "/v2/nodes/"
)

// projectsAPI is a fake Platform API that keeps projects in memory, so writes
// change what reads return. failWrite, when set, answers or breaks a write
// instead of applying it.
type projectsAPI struct {
	*fakeAPI
	mu        sync.Mutex
	projects  []map[string]any
	nodes     []map[string]any // for a project's nodes: id, name, project
	nextID    int
	writes    []string // "METHOD path" of every write that reached the handler
	failWrite string   // failDrop, failDropAfterApply, failEmpty, fail500AfterApply, "redirect", "502", "429" or ""
}

func newProjectsAPI(t *testing.T) *projectsAPI {
	t.Helper()
	t.Cleanup(cli.SetCreateSettle(50*time.Millisecond, 5*time.Millisecond))
	api := &projectsAPI{nextID: 1}
	var srv *fakeAPI
	srv = newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		path, q := r.URL.Path, r.URL.Query()
		if r.Method != http.MethodGet {
			api.writes = append(api.writes, r.Method+" "+path)
			switch api.failWrite {
			case failDrop: // read the request, then hang up without an answer
				drop(w)
				return
			case "502":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("<html>Bad Gateway</html>"))
				return
			case "redirect": // to the list, which a write replayed as a GET would read
				http.Redirect(w, r, projectsPath, http.StatusFound)
				return
			case "303": // "see other", as a server sends after making the change
				http.Redirect(w, r, projectsPath, http.StatusSeeOther)
				return
			case "429":
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"Request was throttled."}}`))
				return
			}
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/projects/"), "/")
		switch {
		case r.Method == http.MethodGet && path == projectsPath:
			rows := []any{}
			for _, p := range api.projects {
				if strings.Contains(strings.ToLower(p["name"].(string)), strings.ToLower(q.Get("name"))) {
					rows = append(rows, p)
				}
			}
			offset, _ := strconv.Atoi(q.Get("offset"))
			writePage(w, srv.URL, path, rows, offset, "offset", offset+2, q)
		case r.Method == http.MethodGet && path == nodesPath:
			rows := []any{}
			for _, n := range api.nodes {
				rows = append(rows, n)
			}
			page, _ := strconv.Atoi(q.Get("page"))
			page = max(page, 1)
			writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, q)
		case r.Method == http.MethodPost && path == projectsPath:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name, _ := body["name"].(string)
			if len(name) > 50 { // the API's validation body, without its envelope
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"name":["Ensure this field has no more than 50 characters."]}`))
				return
			}
			project := map[string]any{
				"id": fmt.Sprintf("PR-%d", api.nextID), "name": name, "description": body["description"],
				"type": "public", "networks": 0, "creator": map[string]any{"email": "dev@example.com"},
				"created_at": "2026-10-19T09:30:00Z",
			}
			api.nextID++
			api.projects = append(api.projects, project)
			switch api.failWrite {
			case failDropAfterApply:
				drop(w)
				return
			case failEmpty:
				w.WriteHeader(http.StatusCreated)
				return
			case fail500AfterApply: // committed, then the response failed
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Internal server error."}}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(project)
		case strings.HasPrefix(path, "/v2/projects/") && id != "":
			// The API takes ids in any case.
			i := slices.IndexFunc(api.projects, func(p map[string]any) bool { return strings.EqualFold(p["id"].(string), id) })
			if i < 0 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Project matches the given query."}}`))
				return
			}
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(api.projects[i])
			case http.MethodPatch:
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				for k, v := range body {
					api.projects[i][k] = v
				}
				if api.failWrite == failEmpty {
					return
				}
				_ = json.NewEncoder(w).Encode(api.projects[i])
			case http.MethodDelete:
				if slices.ContainsFunc(api.nodes, func(n map[string]any) bool { return n["project"] == api.projects[i]["id"] }) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"error":{"code":"protected","message":"The project has active nodes."}}`))
					return
				}
				api.projects = slices.Delete(api.projects, i, i+1)
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	api.fakeAPI = srv
	return api
}

// drop reads the request and closes the connection without a response: a
// write the server got, whose answer never arrives.
func drop(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func (api *projectsAPI) set(change func(api *projectsAPI)) {
	api.mu.Lock()
	defer api.mu.Unlock()
	change(api)
}

func (api *projectsAPI) sent() []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	return slices.Clone(api.writes)
}

func (api *projectsAPI) names() []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	names := make([]string, 0, len(api.projects))
	for _, p := range api.projects {
		names = append(names, p["name"].(string))
	}
	return names
}

func projectsHarness(t *testing.T, api *projectsAPI) *harness {
	t.Helper()
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey
	return h
}

func TestProjectsCreate(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)

	res := h.run("projects", "create", "--name", "staging", "--description", "CI nodes")
	require.Equal(t, 0, res.code, res.err)
	got := decode(t, res.out)
	assert.Equal(t, "chainstack/v0", got["schema"])
	assert.Equal(t, "PR-1", got["id"])
	assert.Equal(t, "CI nodes", got["description"])

	res = h.run("projects", "create", "--name", "stag")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.err, "names are compared whole: staging isn't stag")

	// A name in use is refused, naming the project that has it
	res = h.run("projects", "create", "--name", "staging")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, `a project is already named "staging": PR-1`, errObj["message"])
	assert.Equal(t, "PR-1", errObj["resource_id"])
	assert.Contains(t, errObj["hint"], "--reuse-existing")
	assert.Contains(t, errObj["hint"], "--allow-duplicate")

	// --reuse-existing returns it, and creates nothing
	res = h.run("projects", "create", "--name", "staging", "--reuse-existing")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "PR-1", decode(t, res.out)["id"])
	assert.Contains(t, res.err, `Project PR-1 is already named \"staging\", so it's returned and nothing was created (--reuse-existing).`)

	// --allow-duplicate creates another, with a warning
	res = h.run("projects", "create", "--name", "staging", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "PR-3", decode(t, res.out)["id"])
	assert.JSONEq(t, `{"warning":{"message":"PR-1 is already named \"staging\"; creating another (--allow-duplicate)."}}`, res.err)

	// Two with the name: --reuse-existing can't pick
	res = h.run("projects", "create", "--name", "staging", "--reuse-existing")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, `2 projects are named "staging": PR-1, PR-3; --reuse-existing needs exactly one`, errorOf(t, res.err)["message"])

	res = h.run("projects", "create", "--name", "staging", "--reuse-existing", "--allow-duplicate")
	assert.Equal(t, 1, res.code, "the two flags don't go together")
	assert.Equal(t, []string{"staging", "stag", "staging"}, api.names())

	res = h.run("project", "create")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "invalid", errorOf(t, res.err)["code"])
}

func TestProjectsCreate_DryRunSendsNothing(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)

	res := h.run("projects", "create", "--name", "staging", "--dry-run", "--fields", "id")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v0","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"POST","path":"/v2/projects/","body":{"name":"staging"}},
		"checks":[{"name":"duplicate","result":"pass","detail":"no project is named \"staging\""}]}`, res.out)

	require.Equal(t, 0, h.run("projects", "create", "--name", "staging").code)
	res = h.run("projects", "create", "--name", "staging", "--dry-run", "-o", "table")
	assert.Equal(t, 1, res.code, "a name in use fails the dry run as it fails the create")
	assert.Contains(t, res.out, "POST /v2/projects/")
	assert.Contains(t, res.out, `fail: a project is already named "staging": PR-1`)

	res = h.run("projects", "create", "--name", "staging", "--dry-run", "--allow-duplicate", "-o", "table")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `info: PR-1 is already named "staging"; --allow-duplicate creates another`)
	assert.Empty(t, res.err, "the dry run says it in the plan, not as a warning")

	assert.Equal(t, []string{"POST /v2/projects/"}, api.sent(), "only the real create was sent")
}

func TestProjectsCreate_TheAPIsFieldErrors(t *testing.T) {
	res := projectsHarness(t, newProjectsAPI(t)).run("projects", "create", "--name", strings.Repeat("x", 51))

	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "invalid", errObj["code"])
	assert.Equal(t, map[string]any{"name": []any{"Ensure this field has no more than 50 characters."}}, errObj["fields"],
		"a validation body without the API's envelope still names its fields")
	assert.Equal(t, "the Chainstack API rejected the request", errObj["message"], "never the raw JSON")
}

func TestProjectsCreate_AnUnconfirmedCreate(t *testing.T) {
	t.Run("a project appeared: named, never claimed", func(t *testing.T) {
		// It may be this create's, or another caller's with the same name — the
		// CLI can't tell, so it reports neither as created.
		api := newProjectsAPI(t)
		api.set(func(api *projectsAPI) {
			api.projects = append(api.projects, map[string]any{"id": "PR-0", "name": "staging"})
		})
		api.set(func(api *projectsAPI) { api.failWrite = failDropAfterApply })

		res := projectsHarness(t, api).run("projects", "create", "--name", "staging", "--allow-duplicate")

		assert.Equal(t, 2, res.code)
		assert.Empty(t, res.out)
		lines := strings.Split(strings.TrimSpace(res.err), "\n")
		require.Len(t, lines, 3, "the name-in-use warning, the search's, then the error")
		errObj := errorOf(t, lines[2])
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, "PR-1", errObj["resource_id"], "the new project, not the one there before")
		assert.Equal(t, `the request was sent, but its answer didn't arrive; the change may or may not have been made; `+
			`a project named "staging" appeared after it: PR-1, probably this one`, errObj["message"])
		assert.Equal(t, "Run `chainstack projects get PR-1` to check it. Don't run create again.", errObj["hint"],
			"--reuse-existing would return PR-0, the project there before, so it isn't offered")
	})
	t.Run("--reuse-existing: a project that appeared is returned", func(t *testing.T) {
		api := newProjectsAPI(t)
		api.set(func(api *projectsAPI) { api.failWrite = failDropAfterApply })

		res := projectsHarness(t, api).run("projects", "create", "--name", "staging", "--reuse-existing")

		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "PR-1", decode(t, res.out)["id"])
		assert.Contains(t, res.err, `Project PR-1 named \"staging\" appeared after the create was sent; returning it (--reuse-existing).`)
	})
	t.Run("not applied: outcome unknown", func(t *testing.T) {
		api := newProjectsAPI(t)
		api.set(func(api *projectsAPI) { api.failWrite = failDrop })

		res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

		assert.Equal(t, 2, res.code)
		assert.Empty(t, res.out)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, "network_error", errObj["code"])
		assert.Contains(t, errObj["message"], `no project named "staging" appeared within 50ms, so it probably wasn't made`,
			"it looked for the project, as nodes create does")
		assert.Equal(t, "Run the same create with --reuse-existing to try again safely: it returns the project if it appears after all.",
			errObj["hint"])
	})
	t.Run("a gateway error after sending: outcome unknown", func(t *testing.T) {
		api := newProjectsAPI(t)
		api.set(func(api *projectsAPI) { api.failWrite = "502" })

		res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

		assert.Equal(t, 2, res.code)
		assert.Equal(t, "unknown", errorOf(t, res.err)["outcome"])
	})
	t.Run("a 500 after the project was made: outcome unknown, never 'run it again'", func(t *testing.T) {
		api := newProjectsAPI(t)
		api.set(func(api *projectsAPI) { api.failWrite = fail500AfterApply })

		res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

		assert.Equal(t, 2, res.code)
		assert.Empty(t, res.out)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, "server_error", errObj["code"])
		assert.Equal(t, "PR-1", errObj["resource_id"], "the lookup names what appeared")
		assert.Contains(t, errObj["message"], "the request was sent, and the API answered HTTP 500")
		assert.NotContains(t, errObj["hint"], "Run the command again")
		assert.Equal(t, []string{"staging"}, api.names(), "one project, not two")
	})
	t.Run("never sent: a plain network error", func(t *testing.T) {
		api := newProjectsAPI(t)
		h := projectsHarness(t, api)
		h.transport = refuseWrites{http.DefaultTransport}

		res := h.run("projects", "create", "--name", "staging")

		assert.Equal(t, 2, res.code)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "network_error", errObj["code"])
		assert.NotContains(t, errObj, "outcome", "nothing was sent, so nothing can have changed")
	})
}

// refuseWrites fails every write the way an unreachable host does, before
// anything is sent, and passes reads on.
type refuseWrites struct{ next http.RoundTripper }

func (rt refuseWrites) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		return rt.next.RoundTrip(r)
	}
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
}

func TestWrites_A429IsNotRetried(t *testing.T) {
	api := newProjectsAPI(t)
	api.set(func(api *projectsAPI) { api.failWrite = "429" })

	res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "throttled", errObj["code"])
	assert.InDelta(t, 1, errObj["retry_after"], 0)
	assert.Len(t, api.sent(), 1, "a write is sent once")
}

func TestProjectsUpdate(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	require.Equal(t, 0, h.run("projects", "create", "--name", "staging", "--description", "old").code)

	res := h.run("projects", "update", "PR-1", "--name", "production")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "production", decode(t, res.out)["name"])
	assert.Equal(t, "old", decode(t, res.out)["description"], "only what was passed changes")

	res = h.run("projects", "update", "PR-1", "--description", "")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, decode(t, res.out)["description"], "an empty description clears it")

	res = h.run("projects", "update", "PR-1", "--name", "x", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v0","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"PATCH","path":"/v2/projects/PR-1/","body":{"name":"x"}},
		"checks":[{"name":"project_exists","result":"pass","detail":"PR-1 is \"production\""},
			{"name":"duplicate","result":"pass","detail":"no other project is named \"x\""}]}`, res.out)

	// A name another project has is refused, unless --allow-duplicate
	require.Equal(t, 0, h.run("projects", "create", "--name", "other").code)
	res = h.run("projects", "update", "PR-1", "--name", "other")
	assert.Equal(t, 1, res.code)
	clash := errorOf(t, res.err)
	assert.Equal(t, "duplicate", clash["code"])
	assert.Equal(t, `another project is already named "other": PR-2`, clash["message"])
	require.Equal(t, 0, h.run("projects", "update", "PR-1", "--name", "production").code, "its own name isn't a clash")
	require.Equal(t, 0, h.run("projects", "update", "PR-1", "--name", "other", "--allow-duplicate").code)
	require.Equal(t, 0, h.run("projects", "update", "PR-1", "--name", "production", "--allow-duplicate").code)

	res = h.run("projects", "update", "PR-404", "--name", "x", "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])

	res = h.run("projects", "update", "PR-404", "--name", "x")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "Run `chainstack projects list` for the organization's project ids.", errorOf(t, res.err)["hint"])
	res = h.run("projects", "update", "PR-404", "--name", "other")
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"], "a missing project, not a name clash")

	for _, args := range [][]string{{"PR-1"}, {"PR-1", "--name", ""}} {
		res = h.run(append([]string{"projects", "update"}, args...)...)
		assert.Equal(t, 1, res.code, args)
		assert.Equal(t, "invalid", errorOf(t, res.err)["code"], args)
	}
	assert.Equal(t, []string{
		"POST /v2/projects/", "PATCH /v2/projects/PR-1/", "PATCH /v2/projects/PR-1/",
		"POST /v2/projects/", "PATCH /v2/projects/PR-1/", "PATCH /v2/projects/PR-1/", "PATCH /v2/projects/PR-1/",
	}, api.sent())

	api.set(func(api *projectsAPI) { api.failWrite = failDrop })
	res = h.run("projects", "update", "PR-1", "--name", "y")
	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "PR-1", errObj["resource_id"])
	assert.Contains(t, errObj["hint"], "chainstack projects get PR-1")
}

func TestProjectsDelete(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	for range 3 {
		require.Equal(t, 0, h.run("projects", "create", "--name", "p", "--allow-duplicate").code)
	}

	res := h.run("projects", "delete", "PR-1")
	assert.Equal(t, 1, res.code, "outside a terminal, a delete needs --yes")
	errObj := errorOf(t, res.err)
	assert.Equal(t, "invalid", errObj["code"])
	assert.Equal(t, "Pass --yes to confirm.", errObj["hint"])

	res = h.run("projects", "delete", "PR-1", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v0","deleted":{"kind":"Project","id":"PR-1"}}`, res.out)

	h.inTTY, h.errTTY = true, true
	h.stdin = "n\n"
	res = h.run("projects", "rm", "PR-2")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.err, `Delete project PR-2 ("p")? [y/N]`)
	assert.Contains(t, res.err, "cancelled")

	h.stdin = "\n"
	res = h.run("projects", "rm", "PR-2")
	assert.Equal(t, 1, res.code, "Enter means no")

	h.stdin = "y\n"
	res = h.run("projects", "rm", "PR-2")
	require.Equal(t, 0, res.code, res.err)

	res = h.run("projects", "delete", "PR-404", "--yes")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])

	res = h.run("projects", "delete", "PR-404", "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.out, `"name":"project_exists","result":"fail"`, "the plan prints, as update's does")
	assert.NotContains(t, res.out, "project_empty", "nothing to check in a project that isn't there")
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])

	assert.Equal(t, []string{
		"POST /v2/projects/", "POST /v2/projects/", "POST /v2/projects/",
		"DELETE /v2/projects/PR-1/", "DELETE /v2/projects/PR-2/",
	}, api.sent(), "nothing sent unless confirmed")
}

func TestProjectsDelete_AProjectWithNodes(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	require.Equal(t, 0, h.run("projects", "create", "--name", "busy").code)
	api.set(func(api *projectsAPI) {
		for i := range 7 {
			api.nodes = append(api.nodes, map[string]any{"id": fmt.Sprintf("ND-%d", i), "name": fmt.Sprintf("node-%d", i), "project": "PR-1"})
		}
		api.nodes = append(api.nodes, map[string]any{"id": "ND-X", "name": "elsewhere", "project": "PR-9"})
	})

	res := h.run("projects", "delete", "pr-1", "--yes")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "protected", errObj["code"], "the id in any case, as the API takes it")
	assert.Equal(t, `the project still has nodes: ND-0 ("node-0"), ND-1 ("node-1"), ND-2 ("node-2"), ND-3 ("node-3"), ND-4 ("node-4") and 2 more`,
		errObj["message"])
	assert.Contains(t, errObj["hint"], "chainstack nodes delete")

	res = h.run("projects", "delete", "PR-1", "--dry-run")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.out, `"name":"project_empty","result":"fail"`)
	assert.Equal(t, "protected", errorOf(t, res.err)["code"])
	assert.Len(t, api.sent(), 2, "the create and the refused delete")

	h.inTTY, h.errTTY, h.stdin = true, true, "y\n"
	res = h.run("projects", "delete", "PR-1")
	assert.Equal(t, 1, res.code)
	assert.NotContains(t, res.err, "Delete project", "refused before asking, not after a yes")
	assert.Equal(t, "protected", errorOf(t, res.err[strings.LastIndex(res.err, `{"error"`):])["code"], "after the progress line")
	assert.Len(t, api.sent(), 2, "nothing sent")
	h.inTTY, h.errTTY, h.stdin = false, false, ""

	api.set(func(api *projectsAPI) { api.nodes = nil })
	res = h.run("projects", "delete", "pr-1", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v0","deleted":{"kind":"Project","id":"PR-1"}}`, res.out, "the id as the API has it")
}

func TestWrites_FieldsAreCheckedBeforeSending(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)

	for _, args := range [][]string{
		{"projects", "create", "--name", "x", "--fields", "bogus"},
		{"projects", "update", "PR-1", "--name", "x", "--fields", "bogus"},
		{"projects", "delete", "PR-1", "--yes", "--fields", "id"},
	} {
		res := h.run(args...)
		assert.Equal(t, 1, res.code, args)
		assert.Contains(t, errorOf(t, res.err)["message"], "unknown field", args)
	}
	assert.Empty(t, api.sent())

	res := h.run("projects", "create", "--name", "x", "--fields", "id,members")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v0","id":"PR-1","members":null}`, res.out,
		"a field the API left out is null, not a failure after the write")
}

func TestWrites_AnAnswerWithNothingInIt(t *testing.T) {
	// The API applied the write but sent no resource back, so there's nothing
	// to show: create names the project it finds by name, update its own.
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	api.set(func(api *projectsAPI) { api.failWrite = failEmpty })

	res := h.run("projects", "create", "--name", "staging")
	assert.Equal(t, 2, res.code, "not server_error and 'run it again'")
	assert.Equal(t, "PR-1", errorOf(t, res.err)["resource_id"])

	res = h.run("projects", "update", "PR-1", "--name", "production")
	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "PR-1", errObj["resource_id"])
}

func TestWrites_ARedirectIsTheAnswer(t *testing.T) {
	// A write isn't replayed as a GET on a redirect, and the redirect means it
	// wasn't applied: a plain failure, not "may have been made".
	api := newProjectsAPI(t)
	api.set(func(api *projectsAPI) { api.failWrite = "redirect" })

	res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.NotContains(t, errObj, "outcome")
	assert.Equal(t, http.StatusFound, int(errObj["status"].(float64)))
	assert.Equal(t, "the API answered HTTP 302, a redirect, which chainstack doesn't follow for a change, so it wasn't made",
		errObj["message"], "a same-origin Location names no other host")
	assert.Contains(t, errObj["hint"], "CHAINSTACK_API_URL")
	assert.Empty(t, res.out, "the list it redirects to isn't taken for the project")
}

func TestWrites_A303MayComeAfterTheChange(t *testing.T) {
	api := newProjectsAPI(t)
	api.set(func(api *projectsAPI) { api.failWrite = "303" })

	res := projectsHarness(t, api).run("projects", "create", "--name", "staging")

	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "the API answered HTTP 303, a redirect, which chainstack doesn't follow for a change; "+
		"it usually comes after the change is made; the change may or may not have been made; "+
		`no project named "staging" appeared within 50ms, so it probably wasn't made`, errObj["message"])
	assert.Contains(t, errObj["hint"], "--reuse-existing")
}

func TestWrites_StdoutFailingAfterTheWrite(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	h.failOut = true

	res := h.run("projects", "create", "--name", "staging")

	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "write_error", errObj["code"])
	assert.Equal(t, "PR-1", errObj["resource_id"])
	assert.Contains(t, errObj["message"], "the project was created as PR-1")
	assert.Equal(t, "Don't run the command again. Run `chainstack projects get PR-1` to see it.", errObj["hint"])
}

func TestWrites_NamesAndHints(t *testing.T) {
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	require.Equal(t, 0, h.run("projects", "create", "--name", "staging").code)

	res := h.run("projects", "create", "--name", "  staging  ", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "staging", decode(t, res.out)["name"], "trimmed, as the API stores it")
	assert.Contains(t, res.err, `PR-1 is already named \"staging\"`, "so the name in use is found")

	api.set(func(api *projectsAPI) { api.failWrite = failDrop })
	res = h.run("projects", "create", "--name", "a$(touch x)'b", "--allow-duplicate") // its hint names the list
	assert.Contains(t, errorOf(t, res.err)["hint"], `chainstack projects list --name 'a$(touch x)'\''b'`,
		"a hint someone pastes into a shell keeps the name as text")

	api.set(func(api *projectsAPI) { api.failWrite = "" })
	res = h.run("projects", "update", "PR/1", "--name", "x", "--dry-run")
	assert.Equal(t, 1, res.code, "an id with / is refused, not escaped into the path")
	assert.Empty(t, res.out)
}

func TestProjectsDelete_ThePromptIsTerminalSafe(t *testing.T) {
	// A project name is set by org members and sent by the API: in the prompt
	// it can't set the window title or reorder what's shown.
	api := newProjectsAPI(t)
	h := projectsHarness(t, api)
	require.Equal(t, 0, h.run("projects", "create", "--name", "evil\x1b]0;owned\x07\u202ename").code)
	h.inTTY, h.errTTY = true, true
	h.stdin = "n\n"

	res := h.run("projects", "delete", "PR-1")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.err, "Delete project PR-1 (")
	assert.False(t, strings.ContainsAny(res.err, "\x1b\x07\u202e"), "no raw control or bidi characters: %q", res.err)
}

func TestDryRun_NamesTheOrganization(t *testing.T) {
	api := newProjectsAPI(t)

	// The table says which organization the write would change, before the request
	res := projectsHarness(t, api).run("projects", "create", "--name", "staging", "--dry-run", "-o", "table")
	require.Equal(t, 0, res.code, res.err)
	assert.Regexp(t, `^ORGANIZATION +Acme \(RG-123456\)\nREQUEST +POST /v2/projects/\n`, res.out)
}

func TestDryRun_WhenTheOrganizationCantBeRead(t *testing.T) {
	// A fake API whose organization read fails, with one project named "taken"
	api := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == organizationPath {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"count":1,"next":null,"results":[{"id":"PR-1","name":"taken"}]}`))
	})
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	t.Run("every check passes: the plan shows no organization, and isn't a success", func(t *testing.T) {
		res := h.run("projects", "create", "--name", "staging", "--dry-run")
		assert.Equal(t, 2, res.code, res.err)
		assert.Equal(t, map[string]any{"id": nil, "name": nil}, decode(t, res.out)["organization"])
	})

	t.Run("a check fails: its exit code, as the write would have had", func(t *testing.T) {
		res := h.run("projects", "create", "--name", "taken", "--dry-run")
		assert.Equal(t, 1, res.code, res.err)
		assert.Equal(t, "duplicate", errorOf(t, res.err)["code"])
	})
}

func TestDryRun_AnOrganizationWithoutAnIDIsNoTarget(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"name":"Acme"}`, `{"id":""}`, `[]`} {
		api := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == organizationPath {
				_, _ = w.Write([]byte(body))
				return
			}
			_, _ = w.Write([]byte(`{"count":0,"next":null,"results":[]}`))
		})
		h := newHarness(t, api.URL)
		h.env["CHAINSTACK_API_KEY"] = goodKey

		res := h.run("projects", "create", "--name", "staging", "--dry-run")

		assert.Equal(t, 2, res.code, "%s: %s", body, res.err)
		assert.Equal(t, "server_error", errorOf(t, res.err)["code"], body)
		assert.Equal(t, map[string]any{"id": nil, "name": nil}, decode(t, res.out)["organization"], body)
	}
}
