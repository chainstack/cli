package cloudapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

func TestUserAgent(t *testing.T) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	cases := []struct {
		name   string
		caller cloudapi.Caller
		ver    string
		ci     bool
		want   string
	}{
		{"strips v prefix", cloudapi.Caller{Product: "chainstack"}, "v0.1.0", false, "chainstack/0.1.0 cloud (" + platform + ")"},
		{"dev build", cloudapi.Caller{Product: "chainstack"}, "dev", false, "chainstack/dev cloud (" + platform + ")"},
		{"ci marker", cloudapi.Caller{Product: "chainstack"}, "0.1.0", true, "chainstack/0.1.0 cloud (" + platform + "; ci)"},
		{"other product", cloudapi.Caller{Product: "other"}, "v2.64.0", false, "other/2.64.0 cloud (" + platform + ")"},
		{
			"command and agent",
			cloudapi.Caller{Product: "chainstack", Command: "nodes-create", Agent: "claude-code"},
			"1.0.0", true,
			"chainstack/1.0.0 cloud (" + platform + "; ci) cmd/nodes-create agent/claude-code",
		},
		{
			"a self-chosen agent name becomes a safe token",
			cloudapi.Caller{Product: "chainstack", Command: "auth-status", Agent: "  My Agent (v2)\r\n; DROP "},
			"1.0.0", false,
			"chainstack/1.0.0 cloud (" + platform + ") cmd/auth-status agent/my-agent-v2-drop",
		},
		{
			"a long agent name is cut short",
			cloudapi.Caller{Product: "chainstack", Agent: strings.Repeat("a", 100)},
			"1.0.0", false,
			"chainstack/1.0.0 cloud (" + platform + ") agent/" + strings.Repeat("a", 40),
		},
		{"nothing to name", cloudapi.Caller{Product: "chainstack", Agent: " ;; "}, "1.0.0", false, "chainstack/1.0.0 cloud (" + platform + ")"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, cloudapi.UserAgent(tc.caller, tc.ver, tc.ci))
		})
	}
}

func TestClientSendsUserAgent(t *testing.T) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	cases := []struct {
		ci   string
		want string
	}{
		{"", "chainstack/dev cloud (" + platform + ")"},
		{"false", "chainstack/dev cloud (" + platform + ")"},
		{"0", "chainstack/dev cloud (" + platform + ")"},
		{"true", "chainstack/dev cloud (" + platform + "; ci)"},
		{"1", "chainstack/dev cloud (" + platform + "; ci)"},
	}
	for _, tc := range cases {
		t.Run("CI="+tc.ci, func(t *testing.T) {
			t.Setenv("CI", tc.ci)
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("User-Agent")
				_ = json.NewEncoder(w).Encode(cloudapi.Organization{ID: "RG-1", Name: "Acme"})
			}))
			defer srv.Close()

			_, err := cloudapi.NewClient(srv.URL, "testkey").GetOrganizationV2(context.Background())
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestClientSendsInvocationID(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get(cloudapi.InvocationHeader)+" "+r.Header.Get("User-Agent"))
		_ = json.NewEncoder(w).Encode(cloudapi.Organization{ID: "RG-1", Name: "Acme"})
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "testkey").GetOrganizationV2(context.Background())
	require.NoError(t, err)
	client := cloudapi.NewClient(srv.URL, "testkey", cloudapi.WithCaller("auth-status", "codex", "0f8e6d2a-1b3c-4d5e-8f70-123456789abc"))
	_, err = client.GetOrganizationV2(context.Background())
	require.NoError(t, err)

	require.Len(t, got, 2)
	require.True(t, strings.HasPrefix(got[0], " chainstack/"), "no header without an id: %q", got[0])
	require.True(t, strings.HasPrefix(got[1], "0f8e6d2a-1b3c-4d5e-8f70-123456789abc chainstack/"), got[1])
	require.True(t, strings.HasSuffix(got[1], ") cmd/auth-status agent/codex"), got[1])
}
