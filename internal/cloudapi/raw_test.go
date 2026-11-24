package cloudapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

// offsetPages serves /v2/projects/ in pages of size rows, from total rows
// with ids PR-0, PR-1, …, and `next` links on the API's internal route, as
// production sends them.
func offsetPages(t *testing.T, total, size int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assert.Equal(t, "/v2/projects/", r.URL.Path)
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		rows := []map[string]any{}
		for i := offset; i < min(offset+size, total); i++ {
			rows = append(rows, map[string]any{"id": fmt.Sprintf("PR-%d", i), "extra": i})
		}
		var next any
		if offset+size < total {
			next = fmt.Sprintf("%s/api/core/public/v2/projects/?limit=%d&offset=%d", srv.URL, size, offset+size)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"count": total, "next": next, "results": rows})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func ids(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	out := make([]string, 0, len(items))
	for _, item := range items {
		var row struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(item, &row))
		out = append(out, row.ID)
	}
	return out
}

func TestListProjectsRaw_FetchesEveryPage(t *testing.T) {
	srv, hits := offsetPages(t, 5, 2)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	assert.Equal(t, []string{"PR-0", "PR-1", "PR-2", "PR-3", "PR-4"}, ids(t, list.Items))
	assert.False(t, list.HasMore)
	assert.Equal(t, int32(3), hits.Load())
	assert.JSONEq(t, `{"id":"PR-4","extra":4}`, string(list.Items[4]), "rows pass through as the API sent them")
}

func TestListProjectsRaw_LimitAndHasMore(t *testing.T) {
	cases := []struct {
		limit   int
		want    int
		hasMore bool
		pages   int32
	}{
		{limit: 1, want: 1, hasMore: true, pages: 1},  // inside the first page
		{limit: 2, want: 2, hasMore: true, pages: 1},  // on a page boundary, with a next page
		{limit: 3, want: 3, hasMore: true, pages: 2},  // across pages
		{limit: 5, want: 5, hasMore: false, pages: 3}, // exactly every row
		{limit: 9, want: 5, hasMore: false, pages: 3}, // more than there are
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("limit %d", tc.limit), func(t *testing.T) {
			srv, hits := offsetPages(t, 5, 2)

			list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, tc.limit)

			require.NoError(t, err)
			assert.Len(t, list.Items, tc.want)
			assert.Equal(t, tc.hasMore, list.HasMore)
			assert.Equal(t, tc.pages, hits.Load())
		})
	}
}

func TestListRaw_NeverReturnsAPartialList(t *testing.T) {
	cases := map[string]func(srvURL string, page int) any{
		"a next link that doesn't advance": func(srvURL string, _ int) any {
			return srvURL + "/api/core/public/v2/projects/?offset=2"
		},
		"an unparseable next link": func(string, int) any {
			return "http://[::1/v2/projects/?offset=2"
		},
		"paging past 1,000 pages": func(srvURL string, page int) any {
			return fmt.Sprintf("%s/v2/projects/?offset=%d", srvURL, page+1)
		},
	}
	for name, next := range cases {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				page := int(hits.Add(1))
				_ = json.NewEncoder(w).Encode(map[string]any{
					"next": next(srv.URL, page), "results": []map[string]string{{"id": "PR-1"}},
				})
			}))
			defer srv.Close()

			_, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

			var incomplete *cloudapi.IncompleteListError
			require.ErrorAs(t, err, &incomplete)
			assert.LessOrEqual(t, hits.Load(), int32(1000))
			assert.NotEmpty(t, incomplete.Next, "the link that stopped paging is kept as evidence")
		})
	}
}

// Only a `next` link's query is used: a link naming another host or scheme
// pages on the configured API URL, and the key never goes anywhere else.
func TestListRaw_PagesOnTheConfiguredHostWhateverTheLinkNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") == "1" {
			_, _ = w.Write([]byte(`{"count":2,"next":null,"results":[{"id":"PR-1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"count":2,"next":"https://elsewhere.example.com/v2/projects/?offset=1","results":[{"id":"PR-0"}]}`))
	}))
	defer srv.Close()
	rec := &hostRecorder{}

	list, err := cloudapi.NewClient(srv.URL, "k", cloudapi.WithTransport(rec)).
		ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	assert.Equal(t, []string{"PR-0", "PR-1"}, ids(t, list.Items))
	assert.Equal(t, []string{srv.URL, srv.URL}, rec.hosts)
}

func TestListRaw_AnErrorOnAnyPageFailsTheList(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		next := srv.URL + "/api/core/public/v2/nodes/ND-1/access-rules/?page=2"
		_ = json.NewEncoder(w).Encode(map[string]any{"next": next, "results": []map[string]string{{"id": "NAR-1"}}})
	}))
	defer srv.Close()

	list, err := cloudapi.NewClient(srv.URL, "k").ListAccessRulesRaw(context.Background(), "ND-1", cloudapi.AccessRuleFilter{}, 0)

	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusInternalServerError, apiErr.Status)
	assert.Empty(t, list.Items)
}

func TestDeploymentOptionsRaw_KeepsEveryField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/deployment-options/", r.URL.Path)
		_, _ = w.Write([]byte(`{"options":[{"blockchain":"BC-1","features":[],"new_field":"kept"}]}`))
	}))
	defer srv.Close()

	options, err := cloudapi.NewClient(srv.URL, "k").DeploymentOptionsRaw(context.Background())

	require.NoError(t, err)
	require.Len(t, options, 1)
	assert.JSONEq(t, `{"blockchain":"BC-1","features":[],"new_field":"kept"}`, string(options[0]))
}

func TestGetRaw_PassesTheResourceThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/projects/PR-1/":
			_, _ = w.Write([]byte(`{"id":"PR-1","name":"a"}`))
		case "/v2/nodes/ND-1/access-rules/NAR-1/":
			_, _ = w.Write([]byte(`{"id":"NAR-1","value":"203.0.113.10"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := cloudapi.NewClient(srv.URL, "k")

	project, err := c.GetProjectRaw(context.Background(), "PR-1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"PR-1","name":"a"}`, string(project))

	rule, err := c.GetAccessRuleRaw(context.Background(), "ND-1", "NAR-1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"NAR-1","value":"203.0.113.10"}`, string(rule))
}

// throttleOnce answers the first request with 429 and retryAfter (no header
// when empty), and every later one with an empty project page.
func throttleOnce(t *testing.T, retryAfter string, always bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 || always {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestWithReadRetry(t *testing.T) {
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	cases := []struct {
		name       string
		retryAfter string
		always     bool
		wantHits   int32
		wantErr    bool
	}{
		{"retries once when told to wait 0 seconds", "0", false, 2, false},
		{"an HTTP date in the past waits 0 seconds", past, false, 2, false},
		{"a second 429 is the error", "0", true, 2, true},
		{"over 30 seconds isn't waited out", "31", false, 1, true},
		{"no Retry-After, no retry", "", false, 1, true},
		{"an unparseable Retry-After, no retry", "soon", false, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := throttleOnce(t, tc.retryAfter, tc.always)
			var waits []time.Duration
			c := cloudapi.NewClient(srv.URL, "k", cloudapi.WithReadRetry(30*time.Second, func(wait time.Duration) {
				waits = append(waits, wait)
			}))

			_, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

			assert.Equal(t, tc.wantHits, hits.Load())
			assert.Len(t, waits, int(tc.wantHits-1))
			if tc.wantErr {
				var apiErr *cloudapi.APIError
				require.ErrorAs(t, err, &apiErr)
				assert.Equal(t, http.StatusTooManyRequests, apiErr.Status)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestWithReadRetry_NeverRetriesAWrite(t *testing.T) {
	srv, hits := throttleOnce(t, "0", false)
	c := cloudapi.NewClient(srv.URL, "k", cloudapi.WithReadRetry(30*time.Second, nil))

	_, err := c.CreateAccessRuleRaw(context.Background(), "ND-1", cloudapi.AccessRuleCreate{Type: "ip", Value: "203.0.113.10"})

	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, int32(1), hits.Load())
}

func TestWithoutReadRetry_DoesNotRetry(t *testing.T) {
	srv, hits := throttleOnce(t, "0", false)

	_, err := cloudapi.NewClient(srv.URL, "k").GetProjectRaw(context.Background(), "PR-1")

	require.Error(t, err)
	assert.Equal(t, int32(1), hits.Load())
}

func TestWithReadRetry_LogsBothRequests(t *testing.T) {
	srv, _ := throttleOnce(t, "0", false)
	var logged []int
	c := cloudapi.NewClient(srv.URL, "k",
		cloudapi.WithReadRetry(30*time.Second, nil),
		cloudapi.WithRequestLog(func(r cloudapi.RequestLog) { logged = append(logged, r.Status) }))

	_, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	assert.Equal(t, []int{http.StatusTooManyRequests, http.StatusOK}, logged)
}

// pages serves /v2/projects/ from a list of raw bodies, one per request, and
// counts the requests. "{{next}}" in a body becomes a link to the next page
// on the API's internal route.
func pages(t *testing.T, bodies ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(hits.Add(1))
		body := bodies[min(n, len(bodies))-1]
		next := fmt.Sprintf("%s/api/core/public/v2/projects/?offset=%d", srv.URL, n)
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "{{next}}", next)))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestListRaw_APageWithoutRowsIsIncomplete(t *testing.T) {
	cases := []struct {
		name   string
		bodies []string
		linked bool // a `next` link led to the bad page, so the error carries it
	}{
		{"an empty body on page 2", []string{`{"next":"{{next}}","results":[{"id":"PR-0"}]}`, ``}, true},
		{"an empty body on page 1", []string{``}, false},
		{"a page without results", []string{`{"next":"{{next}}","results":[{"id":"PR-0"}]}`, `{"next":null}`}, true},
		{"a page that isn't an object", []string{`[{"id":"PR-0"}]`}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := pages(t, tc.bodies...)

			list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

			var incomplete *cloudapi.IncompleteListError
			require.ErrorAs(t, err, &incomplete)
			assert.Empty(t, list.Items)
			if tc.linked {
				assert.Equal(t, srv.URL+"/api/core/public/v2/projects/?offset=1", incomplete.Next, "the API's link, not the URL requested")
			} else {
				assert.Empty(t, incomplete.Next, "no link led to the first page")
				assert.Equal(t, "cloud: incomplete list: the API sent a page without its rows", err.Error())
			}
		})
	}
}

func TestListRaw_AnEmptyListIsNotIncomplete(t *testing.T) {
	srv, _ := pages(t, `{"count":0,"next":null,"results":[]}`)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	assert.Empty(t, list.Items)
	assert.False(t, list.HasMore)
}

func TestListRaw_HasMoreUsesTheCount(t *testing.T) {
	// A full page with a `next` link that leads nowhere: count says no rows were left out.
	srv, hits := pages(t, `{"count":2,"next":"{{next}}","results":[{"id":"PR-0"},{"id":"PR-1"}]}`)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 2)

	require.NoError(t, err)
	assert.Len(t, list.Items, 2)
	assert.False(t, list.HasMore)
	assert.Equal(t, int32(1), hits.Load(), "no extra request")
}

func TestListRaw_ALimitMetBeforeAnUnusableLinkReturnsTheRows(t *testing.T) {
	// The rest of the list isn't fetched once --limit is met, so the link is never used.
	srv, hits := pages(t, `{"next":"http://[::1/v2/projects/?offset=1","results":[{"id":"PR-0"}]}`)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 1)

	require.NoError(t, err)
	assert.Len(t, list.Items, 1)
	assert.True(t, list.HasMore)
	assert.Equal(t, int32(1), hits.Load())
}

func TestListRaw_LinksThatLoopFailAtOnce(t *testing.T) {
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		next := srv.URL + "/api/core/public/v2/projects/?offset=1" // page 1 → page 2 → page 2's link back to page 1
		if r.URL.Query().Get("offset") == "1" {
			next = srv.URL + "/api/core/public/v2/projects/"
		}
		_, _ = fmt.Fprintf(w, `{"next":%q,"results":[{"id":"PR-0"}]}`, next)
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	var incomplete *cloudapi.IncompleteListError
	require.ErrorAs(t, err, &incomplete)
	assert.Equal(t, int32(2), hits.Load())
}

func TestWithReadRetry_AHugeRetryAfterIsNotWaitedOut(t *testing.T) {
	srv, hits := throttleOnce(t, "9223372037", false) // overflows a Duration in nanoseconds
	called := false
	c := cloudapi.NewClient(srv.URL, "k", cloudapi.WithReadRetry(30*time.Second, func(time.Duration) { called = true }))

	_, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.Error(t, err)
	assert.Equal(t, int32(1), hits.Load())
	assert.False(t, called)
}

func TestListRaw_CountOnlyWhenReadToTheEnd(t *testing.T) {
	srv, _ := offsetPages(t, 5, 2)
	c := cloudapi.NewClient(srv.URL, "k")

	full, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)
	require.NoError(t, err)
	require.NotNil(t, full.Count)
	assert.Equal(t, 5, *full.Count)

	beyond, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 9)
	require.NoError(t, err)
	require.NotNil(t, beyond.Count, "a limit above the total still reads to the end")

	cut, err := c.ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 3)
	require.NoError(t, err)
	assert.Nil(t, cut.Count, "a limit that stops the read leaves nothing to compare")
}

func TestListRaw_DropsRowsWhoseIDCameBefore(t *testing.T) {
	// A project created between the requests pushes PR-1 onto page 2 as well.
	srv, _ := pages(t,
		`{"count":3,"next":"{{next}}","results":[{"id":"PR-0"},{"id":"PR-1"},{"name":"no id"}]}`,
		`{"count":3,"next":null,"results":[{"id":"PR-1","name":"second copy"},{"id":"PR-2"},{"name":"no id"}]}`)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	require.Len(t, list.Items, 5, "rows without an id are kept")
	assert.JSONEq(t, `{"id":"PR-1"}`, string(list.Items[1]), "the first copy wins")
	assert.JSONEq(t, `{"id":"PR-2"}`, string(list.Items[3]))
	assert.Equal(t, 1, list.Duplicates)
}

func TestListRaw_DuplicatesDontCountTowardTheLimit(t *testing.T) {
	srv, hits := pages(t,
		`{"count":4,"next":"{{next}}","results":[{"id":"PR-0"},{"id":"PR-1"}]}`,
		`{"count":4,"next":"{{next}}","results":[{"id":"PR-1"},{"id":"PR-2"}]}`,
		`{"count":4,"next":null,"results":[{"id":"PR-3"}]}`)

	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, 3)

	require.NoError(t, err)
	assert.Equal(t, []string{"PR-0", "PR-1", "PR-2"}, ids(t, list.Items))
	assert.True(t, list.HasMore)
	assert.Equal(t, int32(2), hits.Load())
}

func TestListRaw_HasMoreAtTheLimit(t *testing.T) {
	cases := []struct {
		name      string
		limit     int
		bodies    []string
		wantIDs   []string
		hasMore   bool
		wantCount any // nil, or the count carried when the list was read to its end
	}{
		{
			name:    "rows fetched and cut win over a count that says otherwise",
			limit:   1,
			bodies:  []string{`{"count":1,"next":null,"results":[{"id":"A"},{"id":"B"}]}`},
			wantIDs: []string{"A"}, hasMore: true,
		},
		{
			name:  "the limit met on the last page, after a dropped duplicate",
			limit: 3,
			bodies: []string{
				`{"count":4,"next":"{{next}}","results":[{"id":"A"},{"id":"B"}]}`,
				`{"count":4,"next":null,"results":[{"id":"B"},{"id":"C"}]}`,
			},
			wantIDs: []string{"A", "B", "C"}, hasMore: false, wantCount: 4,
		},
		{
			name:    "the limit met exactly on the last page",
			limit:   2,
			bodies:  []string{`{"count":2,"next":null,"results":[{"id":"A"},{"id":"B"}]}`},
			wantIDs: []string{"A", "B"}, hasMore: false, wantCount: 2,
		},
		{
			name:    "a next link and no count",
			limit:   2,
			bodies:  []string{`{"next":"{{next}}","results":[{"id":"A"},{"id":"B"}]}`},
			wantIDs: []string{"A", "B"}, hasMore: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := pages(t, tc.bodies...)

			list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(context.Background(), cloudapi.ProjectFilter{}, tc.limit)

			require.NoError(t, err)
			assert.Equal(t, tc.wantIDs, ids(t, list.Items))
			assert.Equal(t, tc.hasMore, list.HasMore)
			if tc.wantCount == nil {
				assert.Nil(t, list.Count)
			} else {
				require.NotNil(t, list.Count)
				assert.Equal(t, tc.wantCount, *list.Count)
			}
		})
	}
}

func TestDecodeErrorOnlyForAResponseThatArrived(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"PR-1","name":`)) // a 200, cut short
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").GetProjectRaw(context.Background(), "PR-1")
	var decodeErr *cloudapi.DecodeError
	require.ErrorAs(t, err, &decodeErr)
	assert.Equal(t, "cloud: decode response: unexpected EOF", err.Error(), "the message names the decode failure")

	_, err = cloudapi.NewClient("https://api.example.test", "k", cloudapi.WithTransport(cutConnection{})).
		GetProjectRaw(context.Background(), "PR-1")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.NotErrorAs(t, err, &decodeErr, "a connection cut before a response isn't a decode error")
}

type cutConnection struct{}

func (cutConnection) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, io.ErrUnexpectedEOF
}

// An error while the body is still arriving is the transport's, not a
// DecodeError: a stall is a timeout, a dropped connection a network error.
func TestABodyThatDoesntFullyArriveIsNotADecodeError(t *testing.T) {
	t.Run("a stall past the deadline", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"id":"PR-1",`))
			w.(http.Flusher).Flush()
			<-release
		}))
		defer srv.Close()
		defer close(release) // runs first: Close waits for the stalled handler
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		_, err := cloudapi.NewClient(srv.URL, "k").GetProjectRaw(ctx, "PR-1")

		require.ErrorIs(t, err, context.DeadlineExceeded)
		var decodeErr *cloudapi.DecodeError
		assert.NotErrorAs(t, err, &decodeErr)
	})

	t.Run("a connection dropped mid-body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"id\":")
			_ = buf.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		_, err := cloudapi.NewClient(srv.URL, "k").GetProjectRaw(context.Background(), "PR-1")

		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		var decodeErr *cloudapi.DecodeError
		assert.NotErrorAs(t, err, &decodeErr)
	})
}

// pagedAPI serves /v2/nodes/ the way production does — `next` links on the
// internal route, keeping the query — paged by page number or offset, and
// records how many requests were in flight at once.
type pagedAPI struct {
	*httptest.Server
	size  int
	style string             // "page" or "offset"
	total func(req int) int  // the row count when the req-th request arrives
	fail  func(page int) int // a status to answer a page with, or 0
	delay time.Duration

	mu       sync.Mutex
	requests int
	inFlight int
	maxInFl  int
	pages    []int
}

func newPagedAPI(t *testing.T, style string, size, total int) *pagedAPI {
	t.Helper()
	api := &pagedAPI{size: size, style: style, total: func(int) int { return total }, fail: func(int) int { return 0 }}
	api.Server = httptest.NewServer(http.HandlerFunc(api.serve))
	t.Cleanup(api.Close)
	return api
}

func (api *pagedAPI) serve(w http.ResponseWriter, r *http.Request) {
	api.mu.Lock()
	api.requests++
	req := api.requests
	api.inFlight++
	api.maxInFl = max(api.maxInFl, api.inFlight)
	api.mu.Unlock()
	defer func() {
		api.mu.Lock()
		api.inFlight--
		api.mu.Unlock()
	}()
	time.Sleep(api.delay)

	page := 1
	if v := r.URL.Query().Get(api.style); v != "" {
		n, _ := strconv.Atoi(v)
		page = n
		if api.style == "offset" {
			page = n/api.size + 1
		}
	}
	api.mu.Lock()
	api.pages = append(api.pages, page)
	api.mu.Unlock()
	if status := api.fail(page); status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Invalid page."}}`))
		return
	}
	total := api.total(req)
	from := (page - 1) * api.size
	if from >= total && page > 1 {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Invalid page."}}`))
		return
	}
	rows := []map[string]string{}
	for i := from; i < min(from+api.size, total); i++ {
		rows = append(rows, map[string]string{"id": fmt.Sprintf("ND-%03d", i)})
	}
	var next any
	if from+api.size < total {
		value := page + 1
		if api.style == "offset" {
			value = from + api.size
		}
		next = fmt.Sprintf("%s/api/core/public/v2/nodes/?limit=%d&%s=%d", api.URL, api.size, api.style, value)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"count": total, "next": next, "results": rows})
}

func wantIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("ND-%03d", i)
	}
	return out
}

func listNodes(t *testing.T, api *pagedAPI, limit int, opts ...cloudapi.Option) (cloudapi.RawList, error) {
	t.Helper()
	return cloudapi.NewClient(api.URL, "k", opts...).ListRawForTest(context.Background(), "/v2/nodes/", limit)
}

func TestListRaw_FetchesPagesSideBySideInOrder(t *testing.T) {
	for _, style := range []string{"page", "offset"} {
		t.Run(style, func(t *testing.T) {
			api := newPagedAPI(t, style, 2, 39) // 20 pages
			api.delay = 20 * time.Millisecond

			list, err := listNodes(t, api, 0)

			require.NoError(t, err)
			assert.Equal(t, wantIDs(39), ids(t, list.Items), "every row, in the API's order")
			assert.Equal(t, 20, api.requests, "each page once")
			assert.Greater(t, api.maxInFl, 1, "pages after the first are fetched side by side")
			assert.LessOrEqual(t, api.maxInFl, 8, "at most 8 at a time")
			require.NotNil(t, list.Count)
			assert.Equal(t, 39, *list.Count)
		})
	}
}

func TestListRaw_ALimitFetchesOnlyThePagesItNeeds(t *testing.T) {
	api := newPagedAPI(t, "page", 2, 20)

	list, err := listNodes(t, api, 5)

	require.NoError(t, err)
	assert.Equal(t, wantIDs(5), ids(t, list.Items))
	assert.True(t, list.HasMore)
	assert.Equal(t, 3, api.requests)
}

func TestListRaw_AListThatGrowsWhileReadIsFinishedByWalking(t *testing.T) {
	api := newPagedAPI(t, "page", 2, 0)
	api.total = func(req int) int { // page 1 counts 6; later requests see 9
		if req == 1 {
			return 6
		}
		return 9
	}

	list, err := listNodes(t, api, 0)

	require.NoError(t, err)
	assert.Equal(t, wantIDs(9), ids(t, list.Items), "the planned 3 pages, then `next` to the end")
}

func TestListRaw_AListThatShrinksWhileReadEndsWithoutAnError(t *testing.T) {
	api := newPagedAPI(t, "page", 2, 0)
	api.total = func(req int) int { // page 1 counts 8 (4 pages); later requests see 5 (3 pages)
		if req == 1 {
			return 8
		}
		return 5
	}

	list, err := listNodes(t, api, 0)

	require.NoError(t, err, "page 4 is past the end now: a changed list, not a failure")
	assert.Equal(t, wantIDs(5), ids(t, list.Items))
	require.NotNil(t, list.Count)
	assert.Equal(t, 5, *list.Count)
}

func TestListRaw_AnAPIErrorOnAnyPageFailsTheReadSideBySide(t *testing.T) {
	api := newPagedAPI(t, "page", 2, 40)
	api.fail = func(page int) int {
		if page == 7 {
			return http.StatusInternalServerError
		}
		return 0
	}

	list, err := listNodes(t, api, 0)

	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr, "the page's own error, not the cancellation of the others")
	assert.Equal(t, http.StatusInternalServerError, apiErr.Status)
	assert.Empty(t, list.Items)
}

func TestListRaw_APageWithoutRowsSideBySideIsWalkedForEvidence(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		if page == 3 {
			_, _ = w.Write([]byte(`{"count":8,"next":null}`)) // no results
			return
		}
		next := fmt.Sprintf("%s/api/core/public/v2/nodes/?limit=2&page=%d", srv.URL, page+1)
		_, _ = fmt.Fprintf(w, `{"count":8,"next":%q,"results":[{"id":"ND-%d-a"},{"id":"ND-%d-b"}]}`, next, page, page)
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	var incomplete *cloudapi.IncompleteListError
	require.ErrorAs(t, err, &incomplete)
	assert.Equal(t, srv.URL+"/api/core/public/v2/nodes/?limit=2&page=3", incomplete.Next, "the API's link to the bad page")
}

func TestListRaw_NoCountMeansOnePageAtATime(t *testing.T) {
	var srv *httptest.Server
	var inFlight, maxInFl atomic.Int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		maxInFl.Store(max(maxInFl.Load(), inFlight.Add(1)))
		defer inFlight.Add(-1)
		time.Sleep(10 * time.Millisecond)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		var next any
		if page < 4 {
			next = fmt.Sprintf("%s/api/core/public/v2/nodes/?page=%d", srv.URL, page+1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"next": next, "results": []map[string]string{{"id": fmt.Sprintf("ND-%d", page)}}})
	}))
	defer srv.Close()

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Len(t, list.Items, 4)
	assert.Equal(t, int32(1), maxInFl.Load())
}

func TestListRaw_SideBySideRequestsAreLoggedOneAtATime(t *testing.T) {
	api := newPagedAPI(t, "page", 2, 30)
	api.delay = 5 * time.Millisecond
	var (
		mu     sync.Mutex
		active int
		paths  []string
	)
	logger := func(r cloudapi.RequestLog) {
		mu.Lock()
		active++
		paths = append(paths, r.Path)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		assert.Equal(t, 1, active, "the log callback never runs twice at once")
		active--
		mu.Unlock()
	}

	_, err := listNodes(t, api, 0, cloudapi.WithRequestLog(logger))

	require.NoError(t, err)
	assert.Len(t, paths, 15)
}

// scripted serves /v2/nodes/ from bodies keyed by the page query value ("" for
// page 1), with {{base}} replaced by the server's URL, and counts requests.
func scripted(t *testing.T, key string, bodies map[string]func(hit int) (int, string)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit := int(hits.Add(1))
		body, ok := bodies[r.URL.Query().Get(key)]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Invalid page."}}`))
			return
		}
		status, text := body(hit)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(strings.ReplaceAll(text, "{{base}}", srv.URL+"/api/core/public/v2/nodes/")))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func ok(body string) func(int) (int, string) {
	return func(int) (int, string) { return http.StatusOK, body }
}

func TestListRaw_APageReadAheadIsUsedOnlyIfThePageBeforeLinksToIt(t *testing.T) {
	// Page 2 came back short, so page 1's plan (offsets 2, 4) would skip D. The
	// read follows the links instead: A–F, each once.
	srv, _ := scripted(t, "offset", map[string]func(int) (int, string){
		"":  ok(`{"count":6,"next":"{{base}}?limit=2&offset=2","results":[{"id":"A"},{"id":"B"}]}`),
		"2": ok(`{"count":6,"next":"{{base}}?limit=2&offset=3","results":[{"id":"C"}]}`),
		"3": ok(`{"count":6,"next":"{{base}}?limit=2&offset=5","results":[{"id":"D"},{"id":"E"}]}`),
		"4": ok(`{"count":6,"next":null,"results":[{"id":"E"},{"id":"F"}]}`),
		"5": ok(`{"count":6,"next":null,"results":[{"id":"F"}]}`),
	})

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Equal(t, []string{"A", "B", "C", "D", "E", "F"}, ids(t, list.Items))
	assert.Zero(t, list.Duplicates)
}

func TestListRaw_AnErrorPastTheLimitDoesntFailARead(t *testing.T) {
	// Page 2 brings the rows to the limit; page 3, read ahead, fails — but isn't needed.
	srv, _ := scripted(t, "page", map[string]func(int) (int, string){
		"":  ok(`{"count":6,"next":"{{base}}?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`),
		"2": ok(`{"count":6,"next":"{{base}}?limit=2&page=3","results":[{"id":"N2"},{"id":"N3"},{"id":"N4"}]}`),
		"3": func(int) (int, string) {
			return http.StatusInternalServerError, `{"error":{"code":"server_error","message":"boom"}}`
		},
	})

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 5)

	require.NoError(t, err)
	assert.Equal(t, []string{"N0", "N1", "N2", "N3", "N4"}, ids(t, list.Items))
	assert.True(t, list.HasMore)
}

func TestListRaw_AnInflatedCountCostsAtMostOneWindow(t *testing.T) {
	srv, hits := scripted(t, "page", map[string]func(int) (int, string){
		"":  ok(`{"count":1000000000,"next":"{{base}}?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`),
		"2": ok(`{"count":1000000000,"next":null,"results":[{"id":"N2"},{"id":"N3"}]}`),
	})

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Len(t, list.Items, 4)
	assert.LessOrEqual(t, hits.Load(), int32(1+8), "page 1 and one window, not ~1,000 requests")
	for range 50 { // no request starts past the first window, whatever the scheduler does
		srv2, hits2 := scripted(t, "page", map[string]func(int) (int, string){
			"":  ok(`{"count":1000000000,"next":"{{base}}?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`),
			"2": ok(`{"count":1000000000,"next":null,"results":[{"id":"N2"},{"id":"N3"}]}`),
		})
		_, err := cloudapi.NewClient(srv2.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)
		require.NoError(t, err)
		require.LessOrEqual(t, hits2.Load(), int32(1+8))
	}
}

func TestListRaw_A429ReadingAheadIsWalkedNotFatal(t *testing.T) {
	page := func(n int, last bool) func(int) (int, string) {
		next := fmt.Sprintf(`"{{base}}?limit=2&page=%d"`, n+1)
		if last {
			next = "null"
		}
		return ok(fmt.Sprintf(`{"count":8,"next":%s,"results":[{"id":"N%d-a"},{"id":"N%d-b"}]}`, next, n, n))
	}
	var throttled atomic.Bool
	srv, _ := scripted(t, "page", map[string]func(int) (int, string){
		"":  page(1, false),
		"2": page(2, false),
		"3": func(hit int) (int, string) { // throttled the first time only
			if throttled.CompareAndSwap(false, true) {
				return http.StatusTooManyRequests, `{"error":{"code":"throttled","message":"slow down"}}`
			}
			return page(3, false)(hit)
		},
		"4": page(4, true),
	})

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Len(t, list.Items, 8)
}

func TestListRaw_AThrottledPageIsRetriedOnceInAllByTheWalk(t *testing.T) {
	// Page 3 is always throttled. Read ahead, it's fetched once, without the
	// client's retry; the walk then fetches it with the retry. So one retry
	// notice, not one per page read ahead and another from the walk.
	var srv *httptest.Server
	var page3 atomic.Int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		if page == 3 {
			page3.Add(1)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"slow down"}}`))
			return
		}
		var next any
		if page < 4 {
			next = fmt.Sprintf("%s/api/core/public/v2/nodes/?limit=2&page=%d", srv.URL, page+1)
		}
		rows := []map[string]string{{"id": fmt.Sprintf("N%d-a", page)}, {"id": fmt.Sprintf("N%d-b", page)}}
		_ = json.NewEncoder(w).Encode(map[string]any{"count": 8, "next": next, "results": rows})
	}))
	defer srv.Close()
	var retries atomic.Int32
	c := cloudapi.NewClient(srv.URL, "k", cloudapi.WithReadRetry(30*time.Second, func(time.Duration) { retries.Add(1) }))

	_, err := c.ListRawForTest(context.Background(), "/v2/nodes/", 0)

	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusTooManyRequests, apiErr.Status)
	assert.Equal(t, int32(3), page3.Load(), "once read ahead, then the walk's request and its one retry")
	assert.Equal(t, int32(1), retries.Load(), "one retry notice, from the walk")
}

func TestListRaw_PagesNoLongerNeededArentLoggedAsFailures(t *testing.T) {
	// Page 1 counts 1,000 rows, so pages 3–9 are read ahead; page 2 ends the
	// list while they're in flight. Cancelling them isn't a failed request, so
	// --verbose shows no status-0 lines for them.
	var srv *httptest.Server
	var hits atomic.Int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Query().Get("page") {
		case "":
			_, _ = fmt.Fprintf(w, `{"count":1000,"next":"%s/api/core/public/v2/nodes/?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`, srv.URL)
		case "2":
			for deadline := time.Now().Add(2 * time.Second); hits.Load() < 9 && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond) // until pages 3–9 are in flight
			}
			_, _ = w.Write([]byte(`{"count":4,"next":null,"results":[{"id":"N2"},{"id":"N3"}]}`))
		default:
			select { // in flight until cancelled
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
	}))
	defer srv.Close()
	var mu sync.Mutex
	var statuses []int
	logger := func(r cloudapi.RequestLog) {
		mu.Lock()
		defer mu.Unlock()
		statuses = append(statuses, r.Status)
	}

	list, err := cloudapi.NewClient(srv.URL, "k", cloudapi.WithRequestLog(logger)).ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Len(t, list.Items, 4)
	assert.Equal(t, int32(9), hits.Load(), "pages 3–9 were in flight")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []int{http.StatusOK, http.StatusOK}, statuses, "pages 1 and 2 only")
}

func TestListRaw_APageTheLinksLeadToThatsGoneIsAnIncompleteList(t *testing.T) {
	// Page 2 was served before the list shrank and still links to page 3, now gone.
	srv, _ := scripted(t, "page", map[string]func(int) (int, string){
		"":  ok(`{"count":6,"next":"{{base}}?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`),
		"2": ok(`{"count":6,"next":"{{base}}?limit=2&page=3","results":[{"id":"N2"},{"id":"N3"}]}`),
	})

	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	var incomplete *cloudapi.IncompleteListError
	require.ErrorAs(t, err, &incomplete, "the list changed: run it again, not not_found")
	assert.Equal(t, "the list changed while it was read: the page the API's link leads to answered 404: Invalid page.",
		incomplete.Reason, "the API's own message is kept as evidence")
	assert.Equal(t, srv.URL+"/api/core/public/v2/nodes/?limit=2&page=3", incomplete.Next)
	assert.Empty(t, list.Items)

	// Page 1's own 404 — no such node, say — stays an API error.
	missing, _ := scripted(t, "page", map[string]func(int) (int, string){})
	_, err = cloudapi.NewClient(missing.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusNotFound, apiErr.Status)
}

func TestListRaw_EveryRequestIsLoggedBeforeTheListReturns(t *testing.T) {
	// Page 2 ends the list while pages 3–9 are still in flight; those that
	// answered must be logged before listRaw returns, not after.
	srv, _ := scripted(t, "page", map[string]func(int) (int, string){
		"":  ok(`{"count":1000,"next":"{{base}}?limit=2&page=2","results":[{"id":"N0"},{"id":"N1"}]}`),
		"2": ok(`{"count":1000,"next":null,"results":[{"id":"N2"},{"id":"N3"}]}`),
		"3": func(int) (int, string) { time.Sleep(200 * time.Millisecond); return http.StatusOK, `{"results":[]}` },
	})
	var mu sync.Mutex
	returned := false
	late := 0
	logger := func(cloudapi.RequestLog) {
		mu.Lock()
		defer mu.Unlock()
		if returned {
			late++
		}
	}

	_, err := cloudapi.NewClient(srv.URL, "k", cloudapi.WithRequestLog(logger)).ListRawForTest(context.Background(), "/v2/nodes/", 0)
	mu.Lock()
	returned = true
	mu.Unlock()
	time.Sleep(300 * time.Millisecond)

	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, late, "no request logged after the list returned")
}

func TestListRaw_TheWalkDoesntWaitForPagesReadAhead(t *testing.T) {
	// Page 2's link carries a cursor page 1's plan didn't, so the read walks from
	// page 2. The planned pages 3–5 are slow; they must be cancelled before the
	// walk, not left running until the read ends.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page := max(1, func() int { n, _ := strconv.Atoi(q.Get("page")); return n }())
		switch {
		case page == 1:
			_, _ = fmt.Fprintf(w, `{"count":10,"next":"%s/api/core/public/v2/nodes/?limit=2&page=2","results":[{"id":"N1"},{"id":"N2"}]}`, srv.URL)
		case page == 2:
			_, _ = fmt.Fprintf(w, `{"count":10,"next":"%s/api/core/public/v2/nodes/?cursor=x&limit=2&page=3","results":[{"id":"N3"},{"id":"N4"}]}`, srv.URL)
		case q.Get("cursor") == "x":
			_, _ = w.Write([]byte(`{"count":10,"next":null,"results":[{"id":"N5"}]}`))
		default: // a planned page read ahead: slow
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			_, _ = w.Write([]byte(`{"count":10,"next":null,"results":[]}`))
		}
	}))
	defer srv.Close()

	start := time.Now()
	list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

	require.NoError(t, err)
	assert.Equal(t, []string{"N1", "N2", "N3", "N4", "N5"}, ids(t, list.Items))
	assert.Less(t, time.Since(start), 2500*time.Millisecond, "the slow pages read ahead (3 s) were cancelled, not waited out")
}

func TestListRaw_AHostileCountIsIgnored(t *testing.T) {
	for _, count := range []string{"-9223372036854775808", "-1", "0", "9223372036854775807"} {
		t.Run(count, func(t *testing.T) {
			srv, _ := scripted(t, "page", map[string]func(int) (int, string){
				"":  ok(`{"count":` + count + `,"next":"{{base}}?limit=1&page=2","results":[{"id":"A"}]}`),
				"2": ok(`{"count":` + count + `,"next":null,"results":[{"id":"B"}]}`),
			})

			list, err := cloudapi.NewClient(srv.URL, "k").ListRawForTest(context.Background(), "/v2/nodes/", 0)

			require.NoError(t, err, "no panic, no failure: the links still lead to the end")
			assert.Equal(t, []string{"A", "B"}, ids(t, list.Items))
		})
	}
}

func TestWithListProgress_ReportsEachPageBeforeTheLast(t *testing.T) {
	// Given a list of 5 rows, 2 a page
	srv, _ := offsetPages(t, 5, 2)
	var got []cloudapi.ListProgress
	ctx := cloudapi.WithListProgress(context.Background(), func(p cloudapi.ListProgress) { got = append(got, p) })

	// When it's read under a progress context
	list, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(ctx, cloudapi.ProjectFilter{}, 0)

	// Then each page but the last reports the rows so far, out of the count
	require.NoError(t, err)
	require.Len(t, list.Items, 5)
	assert.Equal(t, []cloudapi.ListProgress{{Rows: 2, Total: 5}, {Rows: 4, Total: 5}}, got)
}

func TestWithListProgress_TheTotalIsCappedAtTheLimit(t *testing.T) {
	srv, _ := offsetPages(t, 9, 2)
	var got []cloudapi.ListProgress
	ctx := cloudapi.WithListProgress(context.Background(), func(p cloudapi.ListProgress) { got = append(got, p) })

	_, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(ctx, cloudapi.ProjectFilter{}, 5)

	require.NoError(t, err)
	assert.Equal(t, []cloudapi.ListProgress{{Rows: 2, Total: 5}, {Rows: 4, Total: 5}}, got)
}

func TestWithListProgress_NoCountMeansNoTotal(t *testing.T) {
	srv, _ := pages(t, `{"next":"{{next}}","results":[{"id":"PR-0"}]}`, `{"results":[{"id":"PR-1"}]}`)
	var got []cloudapi.ListProgress
	ctx := cloudapi.WithListProgress(context.Background(), func(p cloudapi.ListProgress) { got = append(got, p) })

	_, err := cloudapi.NewClient(srv.URL, "k").ListProjectsRaw(ctx, cloudapi.ProjectFilter{}, 0)

	require.NoError(t, err)
	assert.Equal(t, []cloudapi.ListProgress{{Rows: 1, Total: 0}}, got)
}

// nodePages serves /v2/nodes/ in pages of size rows, from total rows with ids
// ND-0, ND-1, …, by offset.
func nodePages(t *testing.T, total, size int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		rows := []map[string]any{}
		for i := offset; i < min(offset+size, total); i++ {
			rows = append(rows, map[string]any{"id": fmt.Sprintf("ND-%d", i), "n": i})
		}
		var next any
		if offset+size < total {
			next = fmt.Sprintf("%s/api/core/public/v2/nodes/?limit=%d&offset=%d", srv.URL, size, offset+size)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"count": total, "next": next, "results": rows})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestListNodesMatching_StopsOnceTheMatchesAreIn(t *testing.T) {
	everyThirtieth := func(row json.RawMessage) bool {
		var r struct{ N int }
		_ = json.Unmarshal(row, &r)
		return r.N%30 == 0 // ND-0, ND-30, ND-60, … one on every third page
	}

	t.Run("a match past the limit: stop there, has_more", func(t *testing.T) {
		srv, hits := nodePages(t, 300, 10)

		list, err := cloudapi.NewClient(srv.URL, "k").ListNodesMatching(t.Context(), everyThirtieth, 2)

		require.NoError(t, err)
		assert.Equal(t, []string{"ND-0", "ND-30"}, ids(t, list.Items))
		assert.True(t, list.HasMore, "ND-60 matched too")
		assert.Nil(t, list.Count, "the API's count is of every row, not the matches")
		assert.Less(t, hits.Load(), int32(30), "not every page")
	})
	t.Run("exactly the limit matches: read to the end, no has_more", func(t *testing.T) {
		srv, hits := nodePages(t, 60, 10) // ND-0 and ND-30 only

		list, err := cloudapi.NewClient(srv.URL, "k").ListNodesMatching(t.Context(), everyThirtieth, 2)

		require.NoError(t, err)
		assert.Equal(t, []string{"ND-0", "ND-30"}, ids(t, list.Items))
		assert.False(t, list.HasMore, "nothing else matched")
		assert.Equal(t, int32(6), hits.Load(), "every page, to know")
	})
	t.Run("everything matches: one page is enough", func(t *testing.T) {
		srv, hits := nodePages(t, 300, 10)

		list, err := cloudapi.NewClient(srv.URL, "k").ListNodesMatching(t.Context(),
			func(json.RawMessage) bool { return true }, 5)

		require.NoError(t, err)
		assert.Len(t, list.Items, 5)
		assert.True(t, list.HasMore)
		assert.Equal(t, int32(1), hits.Load())
	})
	t.Run("progress counts the rows read, not the matches", func(t *testing.T) {
		srv, _ := nodePages(t, 300, 10)
		var last cloudapi.ListProgress
		ctx := cloudapi.WithListProgress(t.Context(), func(p cloudapi.ListProgress) { last = p })

		_, err := cloudapi.NewClient(srv.URL, "k").ListNodesMatching(ctx, everyThirtieth, 2)

		require.NoError(t, err)
		assert.Equal(t, 300, last.Total)
		assert.GreaterOrEqual(t, last.Rows, 30)
	})
}
