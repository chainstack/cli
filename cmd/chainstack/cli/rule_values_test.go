package cli_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requestsSent is how many requests reached the fake server at all, counted
// before its handler checks the key, so a refused one counts too.
func (api *rulesAPI) requestsSent() int {
	api.fakeAPI.mu.Lock()
	defer api.fakeAPI.mu.Unlock()
	return api.fakeAPI.requests
}

// writesSent is every request the rules fake got that wasn't a read.
func (api *rulesAPI) writesSent() []string {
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

func TestRuleValues_WhatTheRuleTypeCantTakeIsRefusedBeforeAnyWrite(t *testing.T) {
	refused := []struct{ ruleType, value, message string }{
		{"ip", "192.0.2.0/24", "--value isn't a single IP address, which an ip rule needs"},
		{"ip", "192.0.2.999", "--value isn't a single IP address, which an ip rule needs"},
		{"ip", "fe80::1%eth0", "--value isn't a single IP address, which an ip rule needs"},
		{"ip", "example.com", "--value isn't a single IP address, which an ip rule needs"},
		{"origin", "https://example.com/path", "--value has a scheme, such as https://, which an origin rule doesn't take"},
		{"origin", "example.com/path", "--value has a path, which an origin rule can't match: a browser's Origin header never has one"},
		{"origin", "exa mple.com", "--value has a space, which an origin can't"},
	}
	for _, tc := range refused {
		for _, extra := range [][]string{nil, {"--dry-run"}} {
			api := newRulesAPI(t, [3]string{"ip", "1.2.3.4", "deactivated"}, [3]string{"origin", "a.com", "deactivated"})
			h := rulesHarness(t, api)

			res := h.run(append([]string{"access-rules", "create", "ND-1", "--type", tc.ruleType, "--value", tc.value}, extra...)...)
			require.Equal(t, 1, res.code, "create %s %q %v: %s", tc.ruleType, tc.value, extra, res.err)
			assert.Zero(t, api.requestsSent(), "create refuses before any request")
			assert.Empty(t, res.out, "nothing printed as a result")
			errObj := errorOf(t, res.err)
			assert.Equal(t, "invalid", errObj["code"], tc.value)
			assert.Equal(t, tc.message, errObj["message"], tc.value)
			assert.NotContains(t, res.out+res.err, tc.value, "the value isn't repeated")

			rule := "NAR-1" // the ip rule
			if tc.ruleType == "origin" {
				rule = "NAR-2"
			}
			res = h.run(append([]string{"access-rules", "update", "ND-1", rule, "--value", tc.value}, extra...)...)
			require.Equal(t, 1, res.code, "update %s %q %v: %s", tc.ruleType, tc.value, extra, res.err)
			assert.Empty(t, res.out, "nothing printed as a result")
			assert.Equal(t, tc.message, errorOf(t, res.err)["message"], tc.value)
			assert.NotContains(t, res.out+res.err, tc.value, "the value isn't repeated")

			assert.Empty(t, api.writesSent(), "nothing written for %q", tc.value)
		}
	}

	accepted := []struct{ ruleType, value string }{
		{"ip", "203.0.113.7"},
		{"ip", "2001:db8::1"},
		{"ip", "::ffff:192.0.2.1"},
		{"origin", "example.com"},
		{"origin", "*.example.com"},
		{"origin", "*"},
		{"origin", "localhost:3000"},
	}
	for _, tc := range accepted {
		res := rulesHarness(t, newRulesAPI(t)).run("access-rules", "create", "ND-1", "--type", tc.ruleType, "--value", tc.value, "--dry-run")
		assert.Equal(t, 0, res.code, "%s %q: %s", tc.ruleType, tc.value, res.err)
	}
}

func TestRuleValues_UpdatingARuleOfAnUnknownTypeFailsClosed(t *testing.T) {
	// The API's types are ip and origin; one the CLI doesn't know can't be
	// checked, so its --value isn't sent, and the dry run says the same.
	for _, extra := range [][]string{nil, {"--dry-run"}} {
		api := newRulesAPI(t, [3]string{"geo", "EU", "deactivated"})
		res := rulesHarness(t, api).run(append([]string{"access-rules", "update", "ND-1", "NAR-1", "--value", "1.2.3.4"}, extra...)...)

		require.Equal(t, 1, res.code, "%v: %s", extra, res.err)
		assert.Empty(t, res.out)
		errObj := errorOf(t, res.err)
		assert.Equal(t, "invalid", errObj["code"])
		assert.Equal(t, "rule NAR-1's type isn't ip or origin, so --value can't be checked; no update was sent", errObj["message"])
		assert.Empty(t, api.writesSent())
	}
}
