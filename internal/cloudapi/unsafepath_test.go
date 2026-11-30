package cloudapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

// An id that changes the request's path never reaches the API: it decodes an
// escaped / and resolves .., so ND-1/../../projects/PR-1 would be a project.
func TestClient_RefusesAPathAnIDWouldChange(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c := cloudapi.NewClient(srv.URL, "k")
	ctx := context.Background()

	for _, id := range []string{"ND-1/../../projects/PR-1", "..", ".", `ND-1\..`, "ND-1/x"} {
		_, err := c.GetNodeRaw(ctx, id)
		var unsafe *cloudapi.UnsafePathError
		require.ErrorAs(t, err, &unsafe, id)
		assert.NotContains(t, err.Error(), id, "the error carries no part of the path")

		err = c.DeleteNode(ctx, id)
		require.ErrorAs(t, err, &unsafe, id)
	}
	assert.Zero(t, hits.Load(), "nothing was sent")

	_, err := c.GetNodeRaw(ctx, "ND-123-456-789")
	require.NoError(t, err, "an id as listed goes through")
	assert.Equal(t, int32(1), hits.Load())
}
