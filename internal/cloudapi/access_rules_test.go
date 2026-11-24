package cloudapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

const (
	arColPath  = "/v2/nodes/ND-1/access-rules/"
	arItemPath = arColPath + "NAR-1/"
	arBulkPath = arColPath + "bulk-update-status/"

	statusActivated   = "activated"
	statusDeactivated = "deactivated"
)

func TestListAccessRulesForwardsPathAndFilters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != arColPath {
			t.Errorf("path = %q, want %q", r.URL.Path, arColPath)
		}
		q := r.URL.Query()
		if q.Get("type") != "ip" || q.Get("status") != statusActivated {
			t.Errorf("query = %v", q)
		}
		_, _ = w.Write([]byte(`{"count":1,"next":null,"results":[{"id":"NAR-1","type":"ip","value":"203.0.113.4","status":"activated"}]}`))
	}))
	defer srv.Close()

	rules, err := cloudapi.NewClient(srv.URL, "k").ListAccessRulesRaw(context.Background(), "ND-1",
		cloudapi.AccessRuleFilter{Type: "ip", Status: statusActivated}, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"NAR-1"}, ids(t, rules.Items))
}

func TestGetAccessRule(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != arItemPath {
			t.Errorf("path = %q, want %q", r.URL.Path, arItemPath)
		}
		_, _ = w.Write([]byte(`{"id":"NAR-1","node_id":"ND-1","type":"origin","value":"https://app.example.com","status":"activated"}`))
	}))
	defer srv.Close()

	ar, err := cloudapi.NewClient(srv.URL, "k").GetAccessRuleRaw(context.Background(), "ND-1", "NAR-1")
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"NAR-1","node_id":"ND-1","type":"origin","value":"https://app.example.com","status":"activated"}`, string(ar))
}

func TestCreateAccessRule(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != arColPath {
			t.Errorf("path = %q", r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		var body cloudapi.AccessRuleCreate
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.Type != "ip" || body.Value != "203.0.113.4" {
			t.Errorf("body = %+v", body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"NAR-1","node_id":"ND-1","type":"ip","value":"203.0.113.4","status":"deactivated"}`))
	}))
	defer srv.Close()

	ar, err := cloudapi.NewClient(srv.URL, "k").CreateAccessRuleRaw(context.Background(), "ND-1",
		cloudapi.AccessRuleCreate{Type: "ip", Value: "203.0.113.4"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"NAR-1","node_id":"ND-1","type":"ip","value":"203.0.113.4","status":"deactivated"}`, string(ar))
}

func TestUpdateAccessRuleSendsOnlySetFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("method = %s, want PATCH", r.Method)
		}
		if r.URL.Path != arItemPath {
			t.Errorf("path = %q", r.URL.Path)
		}
		// Typed decode proves omitempty: an unset field stays nil, not "".
		var body cloudapi.AccessRuleUpdate
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.Value != nil {
			t.Errorf("value must be omitted when not set, got %q", *body.Value)
		}
		if body.Status == nil || *body.Status != statusActivated {
			t.Errorf("status = %v, want %s", body.Status, statusActivated)
		}
		_, _ = w.Write([]byte(`{"id":"NAR-1","status":"activated"}`))
	}))
	defer srv.Close()

	status := statusActivated
	ar, err := cloudapi.NewClient(srv.URL, "k").UpdateAccessRuleRaw(context.Background(), "ND-1", "NAR-1",
		cloudapi.AccessRuleUpdate{Status: &status})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"NAR-1","status":"activated"}`, string(ar))
}

func TestDeleteAccessRule(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("method = %s, want DELETE", r.Method)
		}
		if r.URL.Path != arItemPath {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	require.NoError(t, cloudapi.NewClient(srv.URL, "k").DeleteAccessRule(context.Background(), "ND-1", "NAR-1"))
}

func TestSetAccessRulesStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != arBulkPath {
			t.Errorf("path = %q", r.URL.Path)
		}
		var body struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.Status != statusDeactivated {
			t.Errorf("status = %q, want %s", body.Status, statusDeactivated)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	require.NoError(t, cloudapi.NewClient(srv.URL, "k").SetAccessRulesStatus(context.Background(), "ND-1", statusDeactivated))
}

func TestCreateAccessRuleAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"validation_error","message":"Invalid input.","fields":{"value":["Enter a valid IPv4 or IPv6 address."]}}}`))
	}))
	defer srv.Close()

	_, err := cloudapi.NewClient(srv.URL, "k").CreateAccessRuleRaw(context.Background(), "ND-1",
		cloudapi.AccessRuleCreate{Type: "ip", Value: "nope"})
	var apiErr *cloudapi.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.Status)
	require.Contains(t, apiErr.Fields["value"], "Enter a valid IPv4 or IPv6 address.")
}
