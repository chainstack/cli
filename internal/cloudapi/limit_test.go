package cloudapi_test

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

// zeros is an endless stream of 0 bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestResponseLimit_ABodyPastTheLimitIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		gzip bool
	}{
		{"as sent", false},
		{"compressed, small on the wire", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := io.LimitReader(zeros{}, cloudapi.MaxResponseBytes+1)
				if !tc.gzip {
					_, _ = io.Copy(w, body)
					return
				}
				assert.Contains(t, r.Header.Get("Accept-Encoding"), "gzip")
				w.Header().Set("Content-Encoding", "gzip")
				gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed) // a valid level can't fail
				_, _ = io.Copy(gz, body)
				_ = gz.Close()
			}))
			defer srv.Close()

			_, err := cloudapi.NewClient(srv.URL, "k.k").GetOrganizationV2(context.Background())

			var tooLarge *cloudapi.ResponseTooLargeError
			require.ErrorAs(t, err, &tooLarge)
			assert.Equal(t, int64(cloudapi.MaxResponseBytes), tooLarge.Limit)
		})
	}
}

func TestResponseLimit_ABodyAtTheLimitIsRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// a JSON object padded with spaces to exactly the limit
		obj := `{"id":"RG-1","name":"Acme"}`
		_, _ = io.WriteString(w, obj+strings.Repeat(" ", cloudapi.MaxResponseBytes-len(obj)))
	}))
	defer srv.Close()

	org, err := cloudapi.NewClient(srv.URL, "k.k").GetOrganizationV2(context.Background())
	require.NoError(t, err)
	assert.NotNil(t, org)
}
