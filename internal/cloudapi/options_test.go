package cloudapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

func TestWithProduct_SetsUserAgentProduct(t *testing.T) {
	// Given a client built with another product token
	t.Setenv("CI", "")
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"id":"RG-1","name":"Acme"}`))
	}))
	defer srv.Close()

	// When it makes a request
	_, err := cloudapi.NewClient(srv.URL, "k", cloudapi.WithProduct("other")).GetOrganizationV2(t.Context())

	// Then the User-Agent names that product
	require.NoError(t, err)
	assert.Equal(t, "other/dev cloud ("+runtime.GOOS+"/"+runtime.GOARCH+")", got)
}

func TestWithRequestLog_ReportsMethodPathAndStatus(t *testing.T) {
	// Given a client with a request log
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var logs []cloudapi.RequestLog
	client := cloudapi.NewClient(srv.URL, "k", cloudapi.WithRequestLog(func(l cloudapi.RequestLog) {
		logs = append(logs, l)
	}))

	// When it makes a request
	_, err := client.GetOrganizationV2(t.Context())

	// Then the log has one entry with the method, path and status
	require.NoError(t, err)
	require.Len(t, logs, 1)
	assert.Equal(t, http.MethodGet, logs[0].Method)
	assert.Equal(t, "/v2/organization/", logs[0].Path)
	assert.Equal(t, http.StatusOK, logs[0].Status)
	assert.GreaterOrEqual(t, logs[0].Duration, time.Duration(0))
}

func TestWithRequestLog_ReportsNoStatusWhenUnreachable(t *testing.T) {
	// Given a client pointed at a closed server
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	var logs []cloudapi.RequestLog
	client := cloudapi.NewClient(srv.URL, "k", cloudapi.WithRequestLog(func(l cloudapi.RequestLog) {
		logs = append(logs, l)
	}))

	// When the request fails before any response
	_, err := client.GetOrganizationV2(t.Context())

	// Then the log still has the request, with status 0
	require.Error(t, err)
	require.Len(t, logs, 1)
	assert.Equal(t, 0, logs[0].Status)
}

func TestWithRequestLog_ReportsARequestTheCallerCancelled(t *testing.T) {
	// Given a client whose request is in flight when its caller cancels it
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	defer srv.Close()
	var logs []cloudapi.RequestLog
	client := cloudapi.NewClient(srv.URL, "k", cloudapi.WithRequestLog(func(l cloudapi.RequestLog) {
		logs = append(logs, l)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-arrived; cancel() }()

	// When the request ends without a response
	_, err := client.GetOrganizationV2(ctx)

	// Then the log has it, with status 0 — only a page a list no longer needs goes unlogged
	require.Error(t, err)
	require.Len(t, logs, 1)
	assert.Equal(t, 0, logs[0].Status)
}

func TestGetOrganizationV2_PassesTheResponseThrough(t *testing.T) {
	// Given a v2 organization with a field the typed v1 struct doesn't have
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/organization/", r.URL.Path)
		_, _ = w.Write([]byte(`{"id":"RG-1","name":"Acme","extra":true}`))
	}))
	defer srv.Close()

	// When it's fetched
	org, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(t.Context())

	// Then every field survives
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"RG-1","name":"Acme","extra":true}`, string(org))
}

func TestAPIError_RetryAfterAndNonJSON(t *testing.T) {
	cases := []struct {
		name           string
		retryAfter     string
		body           string
		wantRetry      int
		wantNoEnvelope bool
		wantNonJSON    bool
	}{
		{"seconds", "7", `{"error":{"code":"throttled","message":"slow down"}}`, 7, false, false},
		{"http date", time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat), `{"error":{"code":"throttled","message":"x"}}`, 90, false, false},
		{"absent", "", `{"error":{"code":"throttled","message":"x"}}`, 0, false, false},
		{"html gateway page", "", `<html><body>Bad Gateway</body></html>`, 0, true, true},
		{"json without envelope", "", `{"detail":"Not found."}`, 0, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given an error response
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			// When a call fails with it
			_, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(t.Context())

			// Then the APIError carries Retry-After and whether the body was JSON
			var apiErr *cloudapi.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.InDelta(t, tc.wantRetry, apiErr.RetryAfter, 2)
			assert.Equal(t, tc.wantNoEnvelope, apiErr.NoEnvelope)
			assert.Equal(t, tc.wantNonJSON, apiErr.NonJSON)
		})
	}
}

func TestNewClient_WithoutOptionsSendsTheDefaults(t *testing.T) {
	// Given a client built without options
	t.Setenv("CI", "")
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// When a request fails
	_, err := cloudapi.NewClient(srv.URL, "k").GetOrganizationV2(t.Context())

	// Then the User-Agent is the default one, and the error is the usual APIError
	assert.Equal(t, "chainstack/dev cloud ("+runtime.GOOS+"/"+runtime.GOARCH+")", got)
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusInternalServerError, apiErr.Status)
}

type cannedResponse struct{ body string }

func (c cannedResponse) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(c.body)),
		Request:    r,
	}, nil
}

func TestWithTransport_AnswersWithoutTheNetwork(t *testing.T) {
	// Given a client whose transport answers every request itself
	client := cloudapi.NewClient("http://api.example.test", "k",
		cloudapi.WithTransport(cannedResponse{body: `{"id":"RG-1","name":"Acme"}`}))

	// When it makes a request to a host that doesn't exist
	org, err := client.GetOrganizationV2(t.Context())

	// Then the transport's answer comes back
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"RG-1","name":"Acme"}`, string(org))
}

func TestUnconfirmedError_OnlyAWriteSentWithoutAnAnswer(t *testing.T) {
	// Given a server that reads each request, then hangs up without answering
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()
	client := cloudapi.NewClient(srv.URL, "k")
	var unconfirmed *cloudapi.UnconfirmedError

	// When a write is sent, it may have been applied
	err := client.DeleteProject(t.Context(), "PR-1")
	require.ErrorAs(t, err, &unconfirmed)
	assert.False(t, unconfirmed.Accepted, "no answer came, so nothing says it was accepted")

	// But a read is just a failed read, as before
	_, err = client.GetProjectRaw(t.Context(), "PR-1")
	require.Error(t, err)
	assert.NotErrorAs(t, err, &unconfirmed)

	// And a write that never connected wasn't sent
	srv.Close()
	err = client.DeleteProject(t.Context(), "PR-1")
	require.Error(t, err)
	assert.NotErrorAs(t, err, &unconfirmed)
}

func TestUnconfirmedError_ATwoHundredThatCantBeReadWasAccepted(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"JSON cut short": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"PR-1","na`))
		},
		"body cut off mid-read": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"PR-1"`))
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a server that answers a create with a 2xx the client can't read
			srv := httptest.NewServer(handler)
			defer srv.Close()

			// When a project is created
			_, err := cloudapi.NewClient(srv.URL, "k").CreateProjectRaw(t.Context(), cloudapi.ProjectChanges{})

			// Then it's unconfirmed, and accepted: the 2xx says the API made it
			var unconfirmed *cloudapi.UnconfirmedError
			require.ErrorAs(t, err, &unconfirmed)
			assert.True(t, unconfirmed.Accepted)
		})
	}
}

func TestUnconfirmedError_AWriteCancelledWhileTheServerHasIt(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		// Given a server that holds each request longer than the caller waits
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		srv.EnableHTTP2 = http2
		srv.StartTLS()
		client := cloudapi.NewClient(srv.URL, "k", cloudapi.WithTransport(srv.Client().Transport))
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)

		// When the caller gives up on a write the server already has
		err := client.DeleteProject(ctx, "PR-1")
		cancel()
		srv.Close()

		// Then it may have been applied
		var unconfirmed *cloudapi.UnconfirmedError
		assert.ErrorAs(t, err, &unconfirmed, "HTTP/2: %v", http2)
	}
}

func TestWrites_AreNotReplayedOnARedirect(t *testing.T) {
	// Given a server that answers every request with a same-origin redirect
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/v2/projects/", http.StatusFound)
	}))
	defer srv.Close()

	// When a write gets one
	_, err := cloudapi.NewClient(srv.URL, "k").CreateProjectRaw(t.Context(), cloudapi.ProjectChanges{})

	// Then the redirect is the answer: one request, an API error, not a GET of
	// the list taken for the project
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusFound, apiErr.Status)
	assert.Equal(t, int32(1), hits.Load())
}

func TestTimeouts_ACreateWaitsLongerThanOtherRequests(t *testing.T) {
	// Given an API that takes 150ms to answer, a 50ms request timeout and a
	// 1s create timeout
	t.Cleanup(cloudapi.SetTimeouts(50*time.Millisecond, time.Second))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"id":"ND-1"}`))
	}))
	defer srv.Close()
	c := cloudapi.NewClient(srv.URL, "k")

	// When a read and a create are sent
	_, readErr := c.GetNodeRaw(t.Context(), "ND-1")
	created, createErr := c.CreateNodeRaw(t.Context(), cloudapi.NodeCreate{Name: "n"})

	// Then the read times out, and the create gets its answer
	require.ErrorIs(t, readErr, context.DeadlineExceeded)
	require.NoError(t, createErr)
	assert.JSONEq(t, `{"id":"ND-1"}`, string(created))
}

func TestTimeouts_ABodyThatStallsTimesOut(t *testing.T) {
	t.Cleanup(cloudapi.SetTimeouts(100*time.Millisecond, time.Second))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":`))
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the rest never comes
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").GetProjectRaw(t.Context(), "PR-1")

	require.ErrorIs(t, err, context.DeadlineExceeded)
	var decodeErr *cloudapi.DecodeError
	assert.NotErrorAs(t, err, &decodeErr, "a body that didn't arrive isn't a decode error")
}
