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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	failStaleBulk     = "stale-bulk"
	failListAfterBulk = "list-after-bulk"
	failConcurrent    = "concurrent"    // a delete also deactivates every other rule, as another caller might
	failLaggingRead   = "lagging-read"  // after a delete, the list still shows the rule
	failConcurrentOn  = "concurrent-on" // a delete also activates every other rule
)

// rulesAPI is a fake Platform API for access-rule writes: node ND-1, a Global
// Node, with its rules in memory; ND-2, a node without access rules (403).
// Ids match in any case, as the API's do.
type rulesAPI struct {
	*fakeAPI
	mu        sync.Mutex
	rules     []map[string]any
	nextID    int
	requests  []string // "METHOD path" of every request
	bodies    []map[string]string
	failWrite string // failDrop, failDropAfterApply, fail500AfterApply, failEmptyObject, failStaleBulk, failListAfterBulk, "429" or ""
	bulked    bool
	lagged    []map[string]any // the list a lagging read returns
}

func newRulesAPI(t *testing.T, rules ...[3]string) *rulesAPI {
	t.Helper()
	api := &rulesAPI{nextID: 1}
	for _, r := range rules { // type, value, status
		api.add(r[0], r[1], r[2])
	}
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
			switch api.failWrite {
			case failDrop:
				drop(w)
				return
			case "429":
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"Request was throttled."}}`))
				return
			}
		}
		parts := strings.Split(strings.Trim(path, "/"), "/") // v2 nodes <node> access-rules [<rule>|bulk-update-status]
		if len(parts) < 4 || parts[0] != "v2" || parts[1] != "nodes" || parts[3] != "access-rules" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case strings.EqualFold(parts[2], "ND-2"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"permission_denied","message":"Node Access Rules feature is not available for this node."}}`))
			return
		case !strings.EqualFold(parts[2], "ND-1"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No Node matches the given query."}}`))
			return
		}
		var body map[string]string
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			_ = json.NewDecoder(r.Body).Decode(&body)
			api.bodies = append(api.bodies, body)
		}
		if len(parts) == 4 {
			switch r.Method {
			case http.MethodGet:
				if api.bulked && api.failWrite == failListAfterBulk {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"Internal server error."}}`))
					return
				}
				rows := []any{}
				shown := api.rules
				if api.lagged != nil {
					shown = api.lagged
				}
				for _, rule := range shown {
					rows = append(rows, rule)
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				page = max(page, 1)
				writePage(w, srv.URL, path, rows, (page-1)*2, "page", page+1, r.URL.Query())
			case http.MethodPost:
				if strings.HasPrefix(body["value"], "-") { // the API's validation body, without its envelope
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"value":["Enter a valid origin."]}`))
					return
				}
				rule := api.add(body["type"], body["value"], "deactivated")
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
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(rule)
			}
			return
		}
		if parts[4] == "bulk-update-status" && r.Method == http.MethodPost {
			api.bulked = true
			for i, rule := range api.rules {
				if api.failWrite != failStaleBulk || i > 0 {
					rule["status"] = body["status"]
				}
			}
			if api.failWrite == failDropAfterApply {
				drop(w)
				return
			}
			return // 200, no body
		}
		i := slices.IndexFunc(api.rules, func(rule map[string]any) bool { return strings.EqualFold(rule["id"].(string), parts[4]) })
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"No NodeAccessRule matches the given query."}}`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(api.rules[i])
		case http.MethodPatch:
			for k, v := range body {
				api.rules[i][k] = v
			}
			if api.failWrite == failEmptyObject {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_ = json.NewEncoder(w).Encode(api.rules[i])
		case http.MethodDelete:
			switch api.failWrite {
			case failLaggingRead:
				api.lagged = slices.Clone(api.rules)
			case failConcurrent:
				for _, rule := range api.rules {
					rule["status"] = "deactivated"
				}
			case failConcurrentOn:
				for _, rule := range api.rules {
					rule["status"] = "activated"
				}
			}
			api.rules = slices.Delete(api.rules, i, i+1)
			if api.failWrite == fail500AfterApply {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
	api.fakeAPI = srv
	return api
}

// add keeps a rule; the caller holds the lock, or the server isn't running.
func (api *rulesAPI) add(ruleType, value, status string) map[string]any {
	rule := map[string]any{
		"id": fmt.Sprintf("NAR-%d", api.nextID), "node_id": "ND-1", "type": ruleType, "value": value, "status": status,
		"created_at": "2026-10-21T09:30:00Z", "updated_at": "2026-10-21T09:30:00Z",
	}
	api.nextID++
	api.rules = append(api.rules, rule)
	return rule
}

func (api *rulesAPI) set(change func(api *rulesAPI)) {
	api.mu.Lock()
	defer api.mu.Unlock()
	change(api)
}

// writes are the non-GET requests the API got.
func (api *rulesAPI) writes() []string {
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

func (api *rulesAPI) statuses() []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	out := make([]string, 0, len(api.rules))
	for _, rule := range api.rules {
		out = append(out, rule["id"].(string)+" "+rule["status"].(string))
	}
	return out
}

func rulesHarness(t *testing.T, api *rulesAPI) *harness {
	t.Helper()
	return projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
}

const rulesPath = "/v2/nodes/ND-1/access-rules/"

func TestAccessRulesCreate(t *testing.T) {
	api := newRulesAPI(t)
	h := rulesHarness(t, api)

	res := h.run("access-rules", "create", "ND-1", "--type", " IP ", "--value", " 203.0.113.10 ")

	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","id":"NAR-1","node_id":"ND-1","type":"ip","value":"203.0.113.10",
		"status":"deactivated","created_at":"2026-10-21T09:30:00Z","updated_at":"2026-10-21T09:30:00Z"}`, res.out)
	assert.Equal(t, []string{"POST " + rulesPath}, api.writes())
	api.mu.Lock()
	assert.Equal(t, map[string]string{"type": "ip", "value": "203.0.113.10"}, api.bodies[0], "trimmed, the type lowercased")
	api.mu.Unlock()

	h.outTTY, h.errTTY = true, true
	res = h.run("access-rule", "create", "ND-1", "--type", "origin", "--value", "*.example.com")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.err, "Created access rule NAR-2 on node ND-1, deactivated: `chainstack access-rules update ND-1 NAR-2 --status activated` activates it.")
}

func TestAccessRulesCreate_Checks(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "2001:db8::1", "activated"})
	h := rulesHarness(t, api)

	for _, tc := range []struct {
		args          []string
		code, message string
	}{
		{[]string{"ND-1", "--value", "1.2.3.4"}, "invalid", "--type must be ip or origin"},
		{[]string{"ND-1", "--type", "cidr", "--value", "1.2.3.0/24"}, "invalid", "--type must be ip or origin"},
		{[]string{"ND-1", "--type", "ip"}, "invalid", "--value is required"},
		{[]string{"ND-1", "--type", "ip", "--value", "  "}, "invalid", "--value is required"},
		{[]string{"..", "--type", "ip", "--value", "1.2.3.4"}, "invalid", "the node id has characters an id doesn't have, so nothing was sent: an id has only letters, digits and -"},
	} {
		res := h.run(append([]string{"access-rules", "create"}, tc.args...)...)
		assert.Equal(t, 1, res.code, tc.args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, tc.code, errObj["code"], tc.args)
		assert.Equal(t, tc.message, errObj["message"], tc.args)
	}

	res := h.run("access-rules", "create", "ND-404", "--type", "ip", "--value", "1.2.3.4")
	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "not_found", errObj["code"])
	assert.Equal(t, "Run `chainstack nodes list` for the organization's node ids.", errObj["hint"])

	res = h.run("access-rules", "create", "ND-2", "--type", "ip", "--value", "1.2.3.4")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["hint"], "only on Global Nodes")
	assert.Empty(t, api.writes(), "nothing sent when a check fails")

	res = h.run("access-rules", "create", "nd-1", "--type", "ip", "--value", "2001:DB8:0::1")
	assert.Equal(t, 1, res.code, "a value in use is refused, however it's written")
	errObj = errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, "nd-1 already has an ip rule for 2001:DB8:0::1: NAR-1, activated", errObj["message"])
	assert.Equal(t, "Pass --reuse-existing to get the existing rule from this command, or --allow-duplicate to add a second one.", errObj["hint"])
	assert.Equal(t, "NAR-1", errObj["resource_id"])
	assert.Empty(t, api.writes())

	res = h.run("access-rules", "create", "nd-1", "--type", "ip", "--value", "2001:db8::1", "--reuse-existing")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.err, `{"warning":{"message":"Access rule NAR-1 on node nd-1 is already an ip rule for 2001:db8::1, `+
		`so it's returned and nothing was created (--reuse-existing)."}}`)
	assert.Equal(t, "NAR-1", decode(t, res.out)["id"], "the rule as the API has it")
	assert.Empty(t, api.writes(), "nothing sent")

	res = h.run("access-rules", "create", "nd-1", "--type", "ip", "--value", "2001:DB8:0::1", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.err, `{"warning":{"message":"Node nd-1 already has an ip rule for 2001:DB8:0::1: NAR-1; adding another (--allow-duplicate)."}}`)
	assert.Equal(t, "NAR-2", decode(t, res.out)["id"])

	res = h.run("access-rules", "create", "ND-1", "--type", "ip", "--value", "2001:db8::1", "--reuse-existing")
	assert.Equal(t, 1, res.code, "two rules for it: --reuse-existing can't pick")
	errObj = errorOf(t, res.err)
	assert.Equal(t, "ND-1 has 2 ip rules for 2001:db8::1: NAR-1, NAR-2; --reuse-existing needs exactly one", errObj["message"])
	assert.Equal(t, "Run `chainstack access-rules list ND-1` to check them, or pass --allow-duplicate to add another.", errObj["hint"])

	res = h.run("access-rules", "create", "ND-1", "--type", "ip", "--value", "1.2.3.4", "--reuse-existing", "--allow-duplicate")
	assert.Equal(t, 1, res.code, "one or the other")

	res = h.run("access-rules", "create", "ND-1", "--type", "origin", "--value", "2001:db8::1")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.err, "warning", "another type's rule isn't the same rule")
}

func TestAccessRulesCreate_DryRun(t *testing.T) {
	api := newRulesAPI(t, [3]string{"origin", "Example.com", "activated"}, [3]string{"ip", "1.2.3.4", "deactivated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "create", "ND-1", "--type", "origin", "--value", "example.org", "--dry-run")

	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"POST","path":"/v2/nodes/ND-1/access-rules/","body":{"type":"origin","value":"example.org"}},
		"checks":[
			{"name":"access_rules","result":"pass","detail":"ND-1 has 2 access rules, 1 activated"},
			{"name":"duplicate","result":"pass","detail":"no origin rule on ND-1 is for example.org"},
			{"name":"status","result":"info","detail":"a new rule starts deactivated, and has no effect until it's activated"}]}`, res.out)

	res = h.run("access-rules", "create", "ND-1", "--type", "origin", "--value", "example.com", "--dry-run")
	assert.Equal(t, 1, res.code, "the exit code create would have had")
	assert.Contains(t, res.out, `{"name":"duplicate","result":"fail","detail":"ND-1 already has an origin rule for example.com: NAR-1, activated"}`)

	res = h.run("access-rules", "create", "ND-1", "--type", "origin", "--value", "example.com", "--dry-run", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `{"name":"duplicate","result":"info","detail":"ND-1 already has an origin rule for example.com: NAR-1; --allow-duplicate adds another"}`)

	res = h.run("access-rules", "create", "ND-1", "--type", "ip", "--value", "1.2.3.4", "--dry-run", "--reuse-existing")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `{"name":"duplicate","result":"info","detail":"NAR-2 is already an ip rule for 1.2.3.4, deactivated: --reuse-existing returns it, and nothing is sent"}`)
	assert.NotContains(t, res.out, `"name":"status"`, "nothing new to start deactivated")

	res = h.run("access-rules", "create", "ND-2", "--type", "ip", "--value", "1.2.3.4", "--dry-run")
	assert.Equal(t, 1, res.code, "the exit code create would have had")
	assert.Contains(t, res.out, `"name":"access_rules","result":"fail"`)
	assert.Empty(t, api.writes())
}

func TestAccessRulesCreate_Unconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		candidate  any
	}{
		{"dropped after the rule was made", failDropAfterApply, "NAR-2"},
		{"a 500 after the rule was made", fail500AfterApply, "NAR-2"},
		{"dropped before it was made", failDrop, nil},
		{"an answer with no rule in it", failEmptyObject, "NAR-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"}) // the same value, there before
			api.set(func(api *rulesAPI) { api.failWrite = tc.fail })

			res := rulesHarness(t, api).run("access-rules", "create", "ND-1", "--type", "ip", "--value", "1.2.3.4", "--allow-duplicate")

			assert.Equal(t, 2, res.code)
			assert.Empty(t, res.out, "never reported as created")
			lines := strings.Split(strings.TrimSpace(res.err), "\n")
			errObj := errorOf(t, lines[len(lines)-1])
			assert.Equal(t, "unknown", errObj["outcome"])
			assert.Equal(t, tc.candidate, errObj["resource_id"], "the new rule, not the one there before")
			assert.NotContains(t, errObj["hint"], "Run the command again")
		})
	}

	t.Run("--reuse-existing returns a rule that appeared", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"})
		api.set(func(api *rulesAPI) { api.failWrite = failDropAfterApply })

		res := rulesHarness(t, api).run("access-rules", "create", "ND-1", "--type", "ip", "--value", "5.6.7.8", "--reuse-existing")

		require.Equal(t, 0, res.code, res.err)
		assert.Equal(t, "NAR-2", decode(t, res.out)["id"])
		assert.Contains(t, res.err, "Access rule NAR-2 for 5.6.7.8 appeared on node ND-1 after the create was sent; returning it (--reuse-existing).")
	})
}

func TestAccessRulesUpdate(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "update", "ND-1", "nar-1", "--status", "Activated")
	require.Equal(t, 0, res.code, "activating doesn't ask: %s", res.err)
	assert.Equal(t, "activated", decode(t, res.out)["status"])

	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", " 5.6.7.8 ", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `{"name":"value","result":"info","detail":"ND-1 then no longer allows 1.2.3.4: no other active ip rule has it"}`)
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", " 5.6.7.8 ")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "5.6.7.8", decode(t, res.out)["value"])
	assert.Contains(t, res.err, `{"warning":{"message":"Node ND-1 no longer allows 1.2.3.4: no other active ip rule has it."}}`,
		"an active rule's old value stops being allowed")
	api.mu.Lock()
	assert.Equal(t, []map[string]string{{"status": "activated"}, {"value": "5.6.7.8"}}, api.bodies, "only what changes")
	api.mu.Unlock()

	for _, tc := range []struct {
		args          []string
		code, message string
	}{
		{[]string{"NAR-1"}, "invalid", "nothing to change"},
		{[]string{"NAR-1", "--status", "on"}, "invalid", "--status must be activated or deactivated"},
		{[]string{"NAR-1", "--value", ""}, "invalid", "--value can't be empty"},
		{[]string{".", "--status", "activated"}, "invalid", "the rule id has characters an id doesn't have, so nothing was sent: an id has only letters, digits and -"},
		{[]string{"NAR-404", "--status", "activated"}, "not_found", "node ND-1 has no access rule NAR-404"},
	} {
		res = h.run(append([]string{"access-rules", "update", "ND-1"}, tc.args...)...)
		assert.Equal(t, 1, res.code, tc.args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, tc.code, errObj["code"], tc.args)
		assert.Equal(t, tc.message, errObj["message"], tc.args)
	}
	assert.Equal(t, "Pass a rule id, as listed by `chainstack access-rules list ND-1`.",
		errorOf(t, h.run("access-rules", "update", "ND-1", "..", "--value", "x").err)["hint"])

	api.set(func(api *rulesAPI) {
		api.add("ip", "9.9.9.9", "deactivated")
		api.add("origin", "a.com", "activated")
		api.add("origin", "9.9.9.8", "activated") // a value an ip rule can take too
	})
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "9.9.9.9")
	assert.Equal(t, 1, res.code, "a value another rule of the type has is refused")
	errObj := errorOf(t, res.err)
	assert.Equal(t, "duplicate", errObj["code"])
	assert.Equal(t, "ND-1 already has another ip rule for 9.9.9.9: NAR-2, deactivated", errObj["message"])
	assert.Equal(t, "Use that rule, or pass --allow-duplicate to give two rules the same value.", errObj["hint"])
	assert.Equal(t, "NAR-2", errObj["resource_id"])
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "5.6.7.8")
	require.Equal(t, 0, res.code, "its own value: %s", res.err)
	assert.NotContains(t, res.err, "no longer allows", "nothing changed")
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "9.9.9.8")
	require.Equal(t, 0, res.code, "another type's rule isn't the same rule: %s", res.err)
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "9.9.9.9", "--allow-duplicate")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "9.9.9.9", decode(t, res.out)["value"])
	api.set(func(api *rulesAPI) {
		api.rules[0]["value"] = "5.6.7.8"
		api.rules = api.rules[:1]
	})

	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--status", "deactivated")
	assert.Equal(t, 1, res.code, "outside a terminal, deactivating needs --yes")
	assert.Equal(t, "Pass --yes to confirm.", errorOf(t, res.err)["hint"])

	h.inTTY, h.errTTY, h.stdin = true, true, "\n"
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--status", "deactivated")
	assert.Equal(t, 1, res.code, "Enter means no")
	assert.Contains(t, res.err, "Deactivate access rule NAR-1 (ip 5.6.7.8, activated) on node ND-1? This leaves the node with "+
		"no active access rules: its endpoints accept requests from any IP address and origin. [y/N]")
	h.inTTY, h.errTTY = false, false

	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--status", "deactivated", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "deactivated", decode(t, res.out)["status"])
	assert.Contains(t, res.err, `{"warning":{"message":"Node ND-1 has no active access rules: its endpoints accept requests from any IP address and origin."}}`)
	assert.Equal(t, slices.Repeat([]string{"PATCH " + rulesPath + "NAR-1/"}, 6), api.writes(),
		"the id as the API has it; nothing sent unless confirmed")
}

func TestAccessRulesUpdate_DryRun(t *testing.T) {
	api := newRulesAPI(t, [3]string{"origin", "a.com", "deactivated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "update", "ND-1", "NAR-1", "--status", "activated", "--value", "b.com", "--dry-run")

	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"PATCH","path":"/v2/nodes/ND-1/access-rules/NAR-1/","body":{"value":"b.com","status":"activated"}},
		"checks":[
			{"name":"rule_exists","result":"pass","detail":"NAR-1 is origin a.com, deactivated"},
			{"name":"duplicate","result":"pass","detail":"no other origin rule on ND-1 is for b.com"},
			{"name":"effect","result":"info","detail":"this turns on the node's origin check: its endpoints refuse requests without an allowed Origin header, which server-side code and curl usually don't send"}]}`,
		res.out)

	api.set(func(api *rulesAPI) {
		api.rules[0]["status"] = "activated"
		api.add("origin", "c.com", "activated")
	})
	res = h.run("access-rules", "update", "ND-1", "NAR-1", "--status", "deactivated", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.out, "effect", "another active origin rule keeps the check on")

	res = h.run("access-rules", "update", "ND-1", "NAR-9", "--status", "deactivated", "--dry-run")
	assert.Equal(t, 1, res.code, "--dry-run never prompts")
	assert.Contains(t, res.out, `{"name":"rule_exists","result":"fail","detail":"node ND-1 has no access rule NAR-9"}`)
	assert.Empty(t, api.writes())
}

func TestAccessRulesDelete(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"}, [3]string{"origin", "a.com", "activated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "delete", "ND-1", "NAR-1")
	assert.Equal(t, 1, res.code, "outside a terminal, a delete needs --yes")
	assert.Equal(t, "Pass --yes to confirm.", errorOf(t, res.err)["hint"])

	h.inTTY, h.errTTY, h.stdin = true, true, "n\n"
	res = h.run("access-rules", "rm", "ND-1", "NAR-1")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.err, `"code":"cancelled"`)
	assert.Contains(t, res.err, "Delete access rule NAR-1 (ip 1.2.3.4, activated) on node ND-1? This leaves the node with no active IP address rules: "+
		"its endpoints accept requests from any IP address that sends an allowed Origin header. [y/N]")
	h.inTTY, h.errTTY = false, false

	res = h.run("access-rules", "delete", "ND-1", "NAR-1", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.out, `{"name":"effect","result":"info","detail":"this leaves the node with no active IP address rules: `+
		`its endpoints accept requests from any IP address that sends an allowed Origin header"}`)

	res = h.run("access-rules", "delete", "ND-1", "NAR-404", "--yes")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "not_found", errorOf(t, res.err)["code"])

	res = h.run("access-rules", "delete", "ND-1", "NAR-1", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","deleted":{"kind":"AccessRule","id":"NAR-1"}}`, res.out)
	assert.Contains(t, res.err, "Node ND-1 has no active IP address rules")
	assert.Equal(t, []string{"NAR-2 activated"}, api.statuses())

	res = h.run("access-rules", "delete", "ND-1", "NAR-2", "--yes", "-o", "table")
	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "DELETED  access rule NAR-2\n", res.out, "words for people; JSON keeps the kind")
	assert.Contains(t, res.err, "Node ND-1 has no active access rules: its endpoints accept requests from any IP address and origin.")
	assert.Equal(t, []string{"DELETE " + rulesPath + "NAR-1/", "DELETE " + rulesPath + "NAR-2/"}, api.writes(), "nothing sent unless confirmed")
}

func TestAccessRules_WhatAChangeTurnsOff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rules  [][3]string
		effect string // "" when the dry run has no effect check
	}{
		{"a deactivated rule", [][3]string{{"ip", "1.1.1.1", "deactivated"}, {"ip", "2.2.2.2", "activated"}}, ""},
		{"another active rule of the type", [][3]string{{"ip", "1.1.1.1", "activated"}, {"ip", "2.2.2.2", "activated"}}, ""},
		{
			"the last active origin rule, an IP rule on",
			[][3]string{{"origin", "a.com", "activated"}, {"ip", "2.2.2.2", "activated"}},
			"this leaves the node with no active origin rules: its endpoints accept requests with any Origin header, or none, from an allowed IP address",
		},
		{
			"the last active rule, another deactivated",
			[][3]string{{"ip", "1.1.1.1", "activated"}, {"origin", "a.com", "deactivated"}},
			"this leaves the node with no active access rules: its endpoints accept requests from any IP address and origin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newRulesAPI(t, tc.rules...)

			res := rulesHarness(t, api).run("access-rules", "delete", "ND-1", "NAR-1", "--dry-run")

			require.Equal(t, 0, res.code, res.err)
			var plan struct{ Checks []map[string]string }
			require.NoError(t, json.Unmarshal([]byte(res.out), &plan))
			var effect string
			for _, c := range plan.Checks {
				if c["name"] == "effect" {
					effect = c["detail"]
				}
			}
			assert.Equal(t, tc.effect, effect)
		})
	}
}

func TestAccessRulesSetStatus(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"}, [3]string{"origin", "a.com", "deactivated"},
		[3]string{"ip", "5.6.7.8", "deactivated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "set-status", "ND-1", "--status", "activated", "--dry-run")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","dry_run":true,"organization":{"id":"RG-123456","name":"Acme"},
		"request":{"method":"POST","path":"/v2/nodes/ND-1/access-rules/bulk-update-status/","body":{"status":"activated"}},
		"checks":[
			{"name":"access_rules","result":"pass","detail":"ND-1 has 3 access rules, 0 activated"},
			{"name":"effect","result":"info","detail":"this turns on the node's IP address check: its endpoints accept requests only from an allowed IP address; this turns on the node's origin check: its endpoints refuse requests without an allowed Origin header, which server-side code and curl usually don't send"}]}`,
		res.out)

	res = h.run("access-rules", "set-status", "ND-1", "--status", "activated", "--fields", "id,status")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","items":[{"id":"NAR-1","status":"activated"},{"id":"NAR-2","status":"activated"},
		{"id":"NAR-3","status":"activated"}],"has_more":false}`, res.out, "the node's rules, read after")

	res = h.run("access-rules", "set-status", "ND-1", "--status", "deactivated")
	assert.Equal(t, 1, res.code, "outside a terminal, deactivating needs --yes")
	assert.Equal(t, "Pass --yes to confirm.", errorOf(t, res.err)["hint"])

	api.set(func(api *rulesAPI) { api.rules[1]["status"] = "deactivated" })
	h.inTTY, h.errTTY, h.stdin = true, true, "no\n"
	res = h.run("access-rules", "set-status", "ND-1", "--status", "deactivated")
	assert.Equal(t, 1, res.code)
	assert.Contains(t, res.err, "Deactivate every access rule on node ND-1 (2 of 3 activated)? This leaves the node with no active access rules: "+
		"its endpoints accept requests from any IP address and origin. [y/N]")
	h.inTTY, h.errTTY = false, false

	res = h.run("access-rules", "set-status", "ND-1", "--status", "deactivated", "--yes")
	require.Equal(t, 0, res.code, res.err)
	assert.Contains(t, res.err, "Node ND-1 has no active access rules")
	assert.Equal(t, []string{"NAR-1 deactivated", "NAR-2 deactivated", "NAR-3 deactivated"}, api.statuses())

	res = h.run("access-rules", "set-status", "ND-1")
	assert.Equal(t, 1, res.code)
	assert.Equal(t, "--status is required", errorOf(t, res.err)["message"])

	assert.Equal(t, []string{"POST " + rulesPath + "bulk-update-status/", "POST " + rulesPath + "bulk-update-status/"}, api.writes(),
		"nothing sent unless confirmed")
}

func TestAccessRulesSetStatus_Outcomes(t *testing.T) {
	t.Run("a rule that doesn't show the status yet", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"}, [3]string{"ip", "5.6.7.8", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = failStaleBulk })

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, "1 of the node's access rules don't show activated yet")
	})
	t.Run("the rules can't be read after", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = failListAfterBulk })

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		assert.NotZero(t, res.code)
		lines := strings.Split(strings.TrimSpace(res.err), "\n")
		assert.Contains(t, lines[0], "This turned on node ND-1's IP address check", "foreseen, since the rules can't be read")
		errObj := errorOf(t, lines[len(lines)-1])
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Contains(t, errObj["message"], "every access rule on the node was activated, but it couldn't be shown")
		assert.Contains(t, errObj["hint"], "Don't run the command again.")
		assert.Equal(t, []string{"NAR-1 activated"}, api.statuses())
	})
	t.Run("unconfirmed", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = failDropAfterApply })

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		assert.Equal(t, 2, res.code)
		assert.Empty(t, res.out)
		lines := strings.Split(strings.TrimSpace(res.err), "\n")
		assert.Contains(t, lines[0], "If the change was made, it turned on node ND-1's IP address check")
		errObj := errorOf(t, lines[len(lines)-1])
		assert.Equal(t, "unknown", errObj["outcome"])
		assert.Equal(t, "ND-1", errObj["resource_id"])
		assert.Equal(t, "Run `chainstack access-rules list ND-1` to see whether it was, before running this again.", errObj["hint"])
	})
	t.Run("a 429 isn't retried", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = "429" })

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		assert.Equal(t, 2, res.code)
		assert.Equal(t, "throttled", errorOf(t, res.err)["code"])
		assert.Len(t, api.writes(), 1)
	})
}

func TestAccessRuleWrites_Unconfirmed(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"}, [3]string{"ip", "5.6.7.8", "activated"})
	h := rulesHarness(t, api)

	api.set(func(api *rulesAPI) { api.failWrite = failEmptyObject })
	res := h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "9.9.9.9")
	assert.Equal(t, 2, res.code)
	assert.Equal(t, "NAR-1", errorOf(t, res.err)["resource_id"], "its own id, not one from the answer")

	api.set(func(api *rulesAPI) { api.failWrite = fail500AfterApply })
	res = h.run("access-rules", "delete", "ND-1", "NAR-2", "--yes")
	assert.Equal(t, 2, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "unknown", errObj["outcome"])
	assert.Equal(t, "NAR-2", errObj["resource_id"])
	assert.Equal(t, "Run `chainstack access-rules get ND-1 NAR-2` to see whether it was, before running this again.", errObj["hint"])
}

func TestAccessRuleWrites_FieldsAreCheckedBeforeSending(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"})
	h := rulesHarness(t, api)

	for _, args := range [][]string{
		{"create", "ND-1", "--type", "ip", "--value", "5.6.7.8", "--fields", "id,bogus"},
		{"update", "ND-1", "NAR-1", "--value", "5.6.7.8", "--fields", "bogus"},
		{"delete", "ND-1", "NAR-1", "--yes", "--fields", "id"},
		{"set-status", "ND-1", "--status", "activated", "--fields", "bogus"},
	} {
		res := h.run(append([]string{"access-rules"}, args...)...)
		assert.Equal(t, 1, res.code, args)
		assert.Contains(t, errorOf(t, res.err)["message"], "unknown field", args)
	}
	assert.Empty(t, api.writes())

	res := h.run("access-rules", "create", "ND-1", "--type", "ip", "--value", "5.6.7.8", "--fields", "id,status")
	require.Equal(t, 0, res.code, res.err)
	assert.JSONEq(t, `{"schema":"chainstack/v1","id":"NAR-2","status":"deactivated"}`, res.out)
}

func TestAccessRulesCreate_TheAPIsFieldErrors(t *testing.T) {
	// A value the CLI lets through and the API refuses: its field errors are shown
	res := rulesHarness(t, newRulesAPI(t)).run("access-rules", "create", "ND-1", "--type", "origin", "--value", "-bad.example.com")

	assert.Equal(t, 1, res.code)
	errObj := errorOf(t, res.err)
	assert.Equal(t, "invalid", errObj["code"])
	assert.Equal(t, map[string]any{"value": []any{"Enter a valid origin."}}, errObj["fields"])
}

func TestAccessRuleWrites_WhatTheNodeIsLeftWith(t *testing.T) {
	const open = "Node ND-1 has no active access rules: its endpoints accept requests from any IP address and origin."
	t.Run("another caller's change while this one waited", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"}, [3]string{"ip", "2.2.2.2", "activated"})
		api.set(func(api *rulesAPI) { api.failWrite = failConcurrent })

		res := rulesHarness(t, api).run("access-rules", "delete", "ND-1", "NAR-1", "--yes")

		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, open, "read after the delete, not foreseen before it")
	})
	t.Run("a read that doesn't show the delete yet", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"})
		api.set(func(api *rulesAPI) { api.failWrite = failLaggingRead })

		res := rulesHarness(t, api).run("access-rules", "delete", "ND-1", "NAR-1", "--yes")

		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, open)
	})
	for _, tc := range []struct {
		name, fail string
		args       []string
	}{
		{"an unconfirmed delete", fail500AfterApply, []string{"delete", "ND-1", "NAR-1", "--yes"}},
		{"an unconfirmed deactivation", failDrop, []string{"update", "ND-1", "NAR-1", "--status", "deactivated", "--yes"}},
		{"an unconfirmed set-status", failDropAfterApply, []string{"set-status", "ND-1", "--status", "deactivated", "--yes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"})
			api.set(func(api *rulesAPI) { api.failWrite = tc.fail })

			res := rulesHarness(t, api).run(append([]string{"access-rules"}, tc.args...)...)

			assert.Equal(t, 2, res.code)
			assert.Contains(t, res.err, "If the change was made, node ND-1 has no active access rules: "+
				"its endpoints accept requests from any IP address and origin.")
		})
	}
	t.Run("a row that can't be read isn't one that doesn't show the status", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "deactivated"})
		api.set(func(api *rulesAPI) { api.rules = append(api.rules, map[string]any{"id": 7, "status": "deactivated"}) })

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "don't show")
	})
}

func TestAccessRuleWrites_WhatAChangeTurnsOn(t *testing.T) {
	const (
		ipOn     = "This turned on node ND-1's IP address check: its endpoints accept requests only from an allowed IP address."
		originOn = "This turned on node ND-1's origin check: its endpoints refuse requests without an allowed Origin header, " +
			"which server-side code and curl usually don't send."
	)
	t.Run("activating the first origin rule", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"}, [3]string{"origin", "a.com", "deactivated"})

		res := rulesHarness(t, api).run("access-rules", "update", "ND-1", "NAR-2", "--status", "activated")

		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, originOn)
		assert.NotContains(t, res.err, "IP address check", "the IP check was on already")
	})
	t.Run("activating a rule of a type already checked", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"}, [3]string{"ip", "2.2.2.2", "deactivated"})

		res := rulesHarness(t, api).run("access-rules", "update", "ND-1", "NAR-2", "--status", "activated")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "warning")
	})
	t.Run("set-status turning both checks on", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "deactivated"}, [3]string{"origin", "a.com", "deactivated"})

		res := rulesHarness(t, api).run("access-rules", "set-status", "ND-1", "--status", "activated")

		require.Equal(t, 0, res.code, res.err)
		assert.Contains(t, res.err, ipOn)
		assert.Contains(t, res.err, originOn)
	})
	t.Run("another caller's activation isn't this change's doing", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"ip", "1.1.1.1", "activated"}, [3]string{"origin", "a.com", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = failConcurrentOn })

		res := rulesHarness(t, api).run("access-rules", "delete", "ND-1", "NAR-1", "--yes")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "This turned on", "a delete turns nothing on")
		assert.Contains(t, res.err, "Node ND-1 has no active IP address rules", "what the node has now, whoever did it")
	})
	t.Run("an activation whose outcome is unknown", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"origin", "a.com", "deactivated"})
		api.set(func(api *rulesAPI) { api.failWrite = failDrop })

		res := rulesHarness(t, api).run("access-rules", "update", "ND-1", "NAR-1", "--status", "activated")

		assert.Equal(t, 2, res.code)
		assert.Contains(t, res.err, "If the change was made, it turned on node ND-1's origin check")
	})
	t.Run("a value change turns nothing on", func(t *testing.T) {
		api := newRulesAPI(t, [3]string{"origin", "a.com", "activated"})

		res := rulesHarness(t, api).run("access-rules", "update", "ND-1", "NAR-1", "--value", "b.com")

		require.Equal(t, 0, res.code, res.err)
		assert.NotContains(t, res.err, "turned on")
		assert.JSONEq(t, `{"warning":{"message":"Node ND-1 no longer allows a.com: no other active origin rule has it."}}`, res.err,
			"only that the old value stops being allowed")
	})
}

func TestAccessRulesUpdate_ValueStillAllowed(t *testing.T) {
	api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "activated"}, [3]string{"ip", "1.2.3.4", "activated"},
		[3]string{"ip", "7.7.7.7", "deactivated"})
	h := rulesHarness(t, api)

	res := h.run("access-rules", "update", "ND-1", "NAR-1", "--value", "5.6.7.8")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.err, "no longer allows", "NAR-2 still allows it")

	res = h.run("access-rules", "update", "ND-1", "NAR-3", "--value", "8.8.8.8")
	require.Equal(t, 0, res.code, res.err)
	assert.NotContains(t, res.err, "no longer allows", "a deactivated rule allowed nothing")
}

func TestAccessRulesUpdate_WildcardStillAllows(t *testing.T) {
	for _, tc := range []struct {
		other string
		warns bool
	}{
		{"*.example.com", false},
		{"*", false},
		{"example.com", true}, // only that exact host
		{"*.other.com", true},
	} {
		api := newRulesAPI(t, [3]string{"origin", "app.example.com", "activated"}, [3]string{"origin", tc.other, "activated"})

		res := rulesHarness(t, api).run("access-rules", "update", "ND-1", "NAR-1", "--value", "b.com")

		require.Equal(t, 0, res.code, res.err)
		if tc.warns {
			assert.Contains(t, res.err, "no longer allows app.example.com", tc.other)
		} else {
			assert.NotContains(t, res.err, "no longer allows", "%s still allows app.example.com", tc.other)
		}
	}
}
