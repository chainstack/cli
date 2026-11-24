package cloudapi

import "fmt"

// APIError is the public API's error envelope ({"error": {...}}) plus the HTTP
// status. Auth failures are coarse: revoked, deleted and wrong keys all surface
// as 401 with code "authentication_failed".
type APIError struct {
	Status  int                 `json:"-"`
	Code    string              `json:"code"`
	Message string              `json:"message"`
	Fields  map[string][]string `json:"fields,omitempty"`

	// RetryAfter is the Retry-After header in seconds (0 when absent).
	RetryAfter int `json:"-"`
	// NoEnvelope is set when the body had no {"error": …} envelope; Message
	// then holds the raw body. NonJSON narrows it: the body wasn't JSON at all
	// (e.g. an HTML gateway page).
	NoEnvelope bool `json:"-"`
	NonJSON    bool `json:"-"`
	// Location is a 3xx answer's Location header. Only a write ends on a 3xx:
	// it isn't followed, so the redirect is the answer.
	Location string `json:"-"`
}

// RedirectError is a redirect to another origin, refused so the API key isn't
// sent there. To is that origin: scheme://host[:port].
type RedirectError struct {
	To string
}

func (e *RedirectError) Error() string {
	return fmt.Sprintf("cloud: refusing cross-origin redirect to %s (would leak the API key)", e.To)
}

// UnconfirmedError is a write the API may have applied: the request was sent,
// but its response didn't arrive in full — a timeout, or a connection dropped
// while waiting or reading — or arrived as a 2xx that couldn't be read.
// Running the write again could apply it twice.
type UnconfirmedError struct {
	Err error
	// Accepted is true when a 2xx answer arrived: the API accepted the write,
	// but its body couldn't be read or named no resource.
	Accepted bool
}

func (e *UnconfirmedError) Error() string { return e.Err.Error() }

func (e *UnconfirmedError) Unwrap() error { return e.Err }

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}
