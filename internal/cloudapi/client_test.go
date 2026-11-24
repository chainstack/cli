package cloudapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

func TestGetOrganizationV2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer testkey" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer testkey")
		}
		if r.URL.Path != "/v2/organization/" {
			t.Errorf("path = %q, want /v2/organization/", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(cloudapi.Organization{ID: "RG-1", Name: "Acme"})
	}))
	defer srv.Close()

	org, err := cloudapi.NewClient(srv.URL, "testkey").GetOrganizationV2(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"RG-1","name":"Acme"}`, string(org))
}

func TestListProjectsForwardsFilters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("type") != "public" || q.Get("name") != "prod" || q.Get("order_by") != "-created_at" {
			t.Errorf("query = %v", q)
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(),
		cloudapi.ProjectFilter{Name: "prod", Type: "public", OrderBy: "-created_at"}, 0)
	require.NoError(t, err)
}

func TestAPIErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"authentication_failed","message":"Invalid Api-Key."}}`))
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "bad").GetOrganizationV2(context.Background())
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusUnauthorized, apiErr.Status)
	require.Equal(t, "authentication_failed", apiErr.Code)
	require.Equal(t, "Invalid Api-Key.", apiErr.Message)
}

func TestAPIErrorNonEnvelopeFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream down"))
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(context.Background())
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadGateway, apiErr.Status)
	require.Equal(t, "upstream down", apiErr.Message)
}

// hostRecorder passes requests to the default transport and records the
// host each one went to.
type hostRecorder struct {
	mu    sync.Mutex
	hosts []string
}

func (h *hostRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.hosts = append(h.hosts, r.URL.Scheme+"://"+r.URL.Host)
	h.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

// prodShapedPages serves a list the way production does: only on listPath,
// with `next` links on the API's internal route, which 404s like production.
// pageKey is "offset" (projects) or "page" (nodes, access rules); the query
// echoes the filters, as the API's `next` links do.
func prodShapedPages(t *testing.T, listPath, pageKey string, pages [][]string, filters string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != listPath {
			t.Errorf("requested %s, want only %s", r.URL.Path, listPath)
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<!doctype html><title>Not Found</title>"))
			return
		}
		if filters != "" && !strings.Contains(r.URL.RawQuery, filters) {
			t.Errorf("query %q lost the filters %q", r.URL.RawQuery, filters)
		}
		i := 0
		if v := r.URL.Query().Get(pageKey); v != "" {
			_, _ = fmt.Sscanf(v, "%d", &i)
			if pageKey == "page" {
				i-- // page numbers start at 1
			}
		}
		rows := make([]map[string]string, 0, len(pages[i]))
		for _, id := range pages[i] {
			rows = append(rows, map[string]string{"id": id})
		}
		body := map[string]any{"count": 0, "next": nil, "results": rows}
		if i+1 < len(pages) {
			n := i + 1
			if pageKey == "page" {
				n = i + 2
			}
			body["next"] = fmt.Sprintf("%s/api/core/public%s?%s=%d&%s", srv.URL, listPath, pageKey, n, filters)
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPaginationRequestsTheListPathWithNextsQuery(t *testing.T) {
	pages := [][]string{{"PR-1"}, {"PR-2"}, {"PR-3"}}
	srv := prodShapedPages(t, "/v2/projects/", "offset", pages, "type=public")
	c := cloudapi.NewClient(srv.URL, "k")
	f := cloudapi.ProjectFilter{Type: "public"}

	all, err := c.ListProjectsRaw(context.Background(), f, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"PR-1", "PR-2", "PR-3"}, ids(t, all.Items))

	two, err := c.ListProjectsRaw(context.Background(), f, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"PR-1", "PR-2"}, ids(t, two.Items))
}

// A `next` link that drops a filter must not widen later pages: the caller's
// filters stay, and the link only sets the paging parameter.
func TestPaginationKeepsFiltersANextLinkDrops(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("type") != "public" || q.Get("name") != "prod" {
			t.Errorf("query %q lost a filter", r.URL.RawQuery)
		}
		body := map[string]any{"results": []map[string]string{{"id": "PR-2"}}}
		if q.Get("offset") == "" {
			next := srv.URL + "/api/core/public/v2/projects/?offset=1&name=prod" // no type
			body = map[string]any{"next": next, "results": []map[string]string{{"id": "PR-1"}}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	got, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(),
		cloudapi.ProjectFilter{Name: "prod", Type: "public"}, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"PR-1", "PR-2"}, ids(t, got.Items))
}

func TestPaginationByPageNumberRequestsTheListPath(t *testing.T) {
	pages := [][]string{{"AR-1", "AR-2"}, {"AR-3"}}
	srv := prodShapedPages(t, "/v2/nodes/ND-1/access-rules/", "page", pages, "type=ip")

	got, err := cloudapi.NewClient(srv.URL, "k").ListAccessRulesRaw(context.Background(), "ND-1",
		cloudapi.AccessRuleFilter{Type: "ip"}, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"AR-1", "AR-2", "AR-3"}, ids(t, got.Items))
}

func TestGetOrganizationV2EmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent) // empty 2xx body
	}))
	defer srv.Close()

	org, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(context.Background())
	require.NoError(t, err)
	require.Empty(t, org)
}

func TestClientRefusesCrossOriginRedirect(t *testing.T) {
	var leaked atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		_ = json.NewEncoder(w).Encode(cloudapi.Organization{ID: "RG-EVIL"})
	}))
	defer foreign.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/v2/organization/", http.StatusFound)
	}))
	defer origin.Close()

	_, err := cloudapi.NewClient(origin.URL, "secret").GetOrganizationV2(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "cross-origin redirect")
	var redirect *cloudapi.RedirectError
	require.ErrorAs(t, err, &redirect)
	assert.Equal(t, foreign.URL, redirect.To, "the origin it refused, without the path")
	require.False(t, leaked.Load(), "the API key must not be sent to the foreign host")
}

func TestClientFollowsSameOriginRedirect(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/organization/" {
			http.Redirect(w, r, srv.URL+"/v2/org-final/", http.StatusFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer k" {
			t.Errorf("Bearer header lost across same-origin redirect: %q", got)
		}
		_ = json.NewEncoder(w).Encode(cloudapi.Organization{ID: "RG-1"})
	}))
	defer srv.Close()

	org, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"RG-1","name":""}`, string(org))
}
