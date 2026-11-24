package cloudapi

import (
	"context"
	"time"
)

// SetTimeouts shortens the request and node-create timeouts, and returns a
// func that puts them back.
func SetTimeouts(request, create time.Duration) func() {
	oldRequest, oldCreate := requestTimeout, createTimeout
	requestTimeout, createTimeout = request, create
	return func() { requestTimeout, createTimeout = oldRequest, oldCreate }
}

// ListRawForTest exposes listRaw on any path, for the paging tests.
func (c *Client) ListRawForTest(ctx context.Context, path string, limit int) (RawList, error) {
	return c.listRaw(ctx, c.baseURL+path, limit)
}
