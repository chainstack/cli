package cloudapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chainstack/cli/internal/version"
)

// Client is a client for the Chainstack public API. baseURL is the host without
// a version segment (e.g. https://api.chainstack.com); each call appends /v1 or
// /v2 per the resource.
type Client struct {
	baseURL      string
	apiKey       string
	caller       Caller
	userAgent    string // from caller, set once the options have run
	invocationID string
	logRequest   func(RequestLog)
	readRetry    *readRetry
	httpClient   *http.Client
	// callbacks serialises the request-log and retry callbacks, which a list
	// fetching pages side by side calls from several goroutines.
	callbacks sync.Mutex
}

// requestTimeout bounds one request, from sending it to reading its body;
// tests shorten it.
var requestTimeout = 30 * time.Second

// createTimeout bounds a node or project create. The API can hold a create
// while the organization's other creates finish, and a create given up on too
// early leaves its outcome unknown.
var createTimeout = 2 * time.Minute

// readRetry is the one retry a GET gets on 429; see WithReadRetry.
type readRetry struct {
	maxWait time.Duration
	onRetry func(wait time.Duration)
}

// Option customizes a Client: the commands set the User-Agent product, the
// request log and the read retry; tests set the transport.
type Option func(*Client)

// RequestLog describes one HTTP request after it completes. It carries no
// headers or bodies, so it never holds the API key.
type RequestLog struct {
	Method   string
	Path     string // path and query, without scheme and host
	Status   int    // 0 when no response arrived
	Duration time.Duration
}

// WithTransport sets the HTTP transport, so a test can answer or fail a request
// without the network. The redirect check and timeout stay as they are.
func WithTransport(rt http.RoundTripper) Option {
	return func(c *Client) {
		c.httpClient.Transport = rt
	}
}

// WithRequestLog calls fn after every request, e.g. for a --verbose line.
func WithRequestLog(fn func(RequestLog)) Option {
	return func(c *Client) {
		c.logRequest = fn
	}
}

// WithReadRetry retries a GET once when the API answers 429 with a Retry-After
// of maxWait or less, calling onRetry with the wait first. A 429 without a
// usable Retry-After, a longer wait, a second 429 and every write return the
// error as before.
func WithReadRetry(maxWait time.Duration, onRetry func(wait time.Duration)) Option {
	return func(c *Client) {
		c.readRetry = &readRetry{maxWait: maxWait, onRetry: onRetry}
	}
}

// NewClient builds a client that authenticates with the given API key.
func NewClient(apiURL, apiKey string, opts ...Option) *Client {
	c := &Client{
		baseURL: strings.TrimRight(apiURL, "/"),
		apiKey:  apiKey,
		caller:  Caller{Product: DefaultProduct},
		httpClient: &http.Client{
			// Each request has its own timeout: see requestTimeout.
			// Fail closed on a cross-origin redirect: stdlib only strips the
			// Authorization header across a different domain, so a same-host
			// https->http downgrade would otherwise leak the API key.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if via[0].Method != http.MethodGet {
					// Following would replay a write as a GET; its 3xx is the answer,
					// and the write wasn't applied.
					return http.ErrUseLastResponse
				}
				if len(via) >= 10 {
					return fmt.Errorf("cloud: stopped after %d redirects", len(via))
				}
				if prev := via[len(via)-1]; !sameOrigin(req.URL.String(), prev.URL.String()) {
					return &RedirectError{To: req.URL.Scheme + "://" + req.URL.Host}
				}
				return nil
			},
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	c.userAgent = UserAgent(c.caller, version.Version, runningInCI())
	return c
}

// ProjectFilter maps to the /v1/projects query params.
type ProjectFilter struct {
	Name    string
	Type    string
	OrderBy string
}

func (f ProjectFilter) values() url.Values {
	q := url.Values{}
	if f.Name != "" {
		q.Set("name", f.Name)
	}
	if f.Type != "" {
		q.Set("type", f.Type)
	}
	if f.OrderBy != "" {
		q.Set("order_by", f.OrderBy)
	}
	return q
}

// GetOrganizationV2 returns the API key's organization from v2, as the raw
// JSON object, for callers that pass the API's response through unchanged.
func (c *Client) GetOrganizationV2(ctx context.Context) (json.RawMessage, error) {
	var org json.RawMessage
	err := c.getInto(ctx, c.resourceURL("v2", "/organization/", nil), &org)
	return org, err
}

// AccessRuleFilter maps to the /v2 node access-rules query params.
type AccessRuleFilter struct {
	Type, Status string
}

func (f AccessRuleFilter) values() url.Values {
	q := url.Values{}
	setIf(q, "type", f.Type)
	setIf(q, "status", f.Status)
	return q
}

// AccessRuleCreate is the create body; node_id comes from the path, status
// defaults server-side.
type AccessRuleCreate struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// AccessRuleUpdate is the PATCH body; only non-nil fields are sent (type is
// immutable).
type AccessRuleUpdate struct {
	Value  *string `json:"value,omitempty"`
	Status *string `json:"status,omitempty"`
}

// accessRulesPath is the collection path for a node's access rules (v2, nested).
func accessRulesPath(nodeID string) string {
	return "/nodes/" + url.PathEscape(nodeID) + "/access-rules/"
}

// DeleteAccessRule removes an access rule.
func (c *Client) DeleteAccessRule(ctx context.Context, nodeID, ruleID string) error {
	return c.sendInto(ctx, http.MethodDelete, c.resourceURL("v2", accessRulesPath(nodeID)+url.PathEscape(ruleID)+"/", nil), nil, nil)
}

// SetAccessRulesStatus activates or deactivates every access rule on a node.
func (c *Client) SetAccessRulesStatus(ctx context.Context, nodeID, status string) error {
	body := struct {
		Status string `json:"status"`
	}{Status: status}
	return c.sendInto(ctx, http.MethodPost, c.resourceURL("v2", accessRulesPath(nodeID)+"bulk-update-status/", nil), body, nil)
}

func setIf(q url.Values, key, val string) {
	if val != "" {
		q.Set(key, val)
	}
}

func (c *Client) resourceURL(apiVersion, path string, q url.Values) string {
	u := c.baseURL + "/" + apiVersion + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// getInto performs a GET and decodes a 2xx JSON body into out.
func (c *Client) getInto(ctx context.Context, rawURL string, out any) error {
	return c.sendInto(ctx, http.MethodGet, rawURL, nil, out)
}

// sendInto does an HTTP request with an optional JSON body. nil body sends no
// payload; nil out discards the response (tolerating an empty 2xx like 204).
func (c *Client) sendInto(ctx context.Context, method, rawURL string, body, out any) error {
	return c.send(ctx, method, rawURL, body, out, true, requestTimeout)
}

// send is sendInto, with retry false for a read that skips WithReadRetry's
// retry — a page read ahead, which the walk fetches again on a 429 — and the
// request's timeout.
func (c *Client) send(ctx context.Context, method, rawURL string, body, out any, retry bool, timeout time.Duration) (err error) {
	var payload []byte
	if body != nil {
		buf, encodeErr := json.Marshal(body)
		if encodeErr != nil {
			return fmt.Errorf("cloud: encode request: %w", encodeErr)
		}
		payload = buf
	}
	resp, cancel, err := c.do(ctx, method, rawURL, payload, timeout)
	if err != nil {
		return err
	}
	// The closure calls the latest request's cancel, once its body is read: a
	// retry replaces it.
	defer func() { cancel() }() //nolint:gocritic // deferUnlambda: `defer cancel()` would bind the first request's

	if method != http.MethodGet {
		defer func() { err = unconfirmed(err, resp != nil) }()
	}
	if wait, ok := c.retryWait(method, resp); retry && ok {
		_ = resp.Body.Close()
		cancel()
		if c.readRetry.onRetry != nil {
			c.callbacks.Lock()
			c.readRetry.onRetry(wait)
			c.callbacks.Unlock()
		}
		if err = sleep(ctx, wait); err != nil {
			return fmt.Errorf("cloud: request %s: %w", rawURL, err)
		}
		if resp, cancel, err = c.do(ctx, method, rawURL, payload, timeout); err != nil {
			return err
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp)
	}
	if out == nil {
		return nil
	}
	// Read the whole body first, so a timeout or a dropped connection while
	// it arrives stays a network error; only JSON that arrived and can't be
	// decoded is a DecodeError.
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if readErr != nil {
		return fmt.Errorf("cloud: read response %s: %w", rawURL, readErr)
	}
	if len(data) > MaxResponseBytes {
		return &ResponseTooLargeError{Limit: MaxResponseBytes}
	}
	// Tolerate an empty 2xx body (e.g. 204): io.EOF means nothing to decode.
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return &DecodeError{Err: err}
	}
	return nil
}

// do sends one request, with a JSON payload when payload is non-nil. The
// request, and reading its body, must finish within timeout; the returned
// func releases the timer once the body is read.
func (c *Client) do(ctx context.Context, method, rawURL string, payload []byte, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	var reader io.Reader = http.NoBody
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, reader)
	if err != nil {
		cancel()
		return nil, func() {}, fmt.Errorf("cloud: build request: %w", err)
	}
	if unsafePath(req.URL) {
		cancel()
		return nil, func() {}, &UnsafePathError{}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if c.invocationID != "" {
		req.Header.Set(InvocationHeader, c.invocationID)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	// A write counts as sent once it has a connection: from there the server
	// may get it, even if the error comes first (HTTP/2, a cancel mid-write).
	// That errs to "may have been applied"; a dial or TLS failure stays unsent.
	var sent atomic.Bool
	if method != http.MethodGet {
		req = req.WithContext(httptrace.WithClientTrace(reqCtx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { sent.Store(true) },
		}))
	}
	start := time.Now()
	resp, err := c.httpClient.Do(req) //nolint:gosec // G107: URL from the user's config
	if err != nil {
		cancel()
		if !errors.Is(context.Cause(ctx), ErrNotNeeded) { // a request no longer needed didn't fail
			c.reportRequest(req, 0, start)
		}
		err = fmt.Errorf("cloud: request %s: %w", rawURL, err)
		if sent.Load() {
			err = &UnconfirmedError{Err: err}
		}
		return nil, func() {}, err
	}
	c.reportRequest(req, resp.StatusCode, start)
	return resp, cancel, nil
}

// unconfirmed marks a write's error once its response has arrived: a 2xx body
// that couldn't be read or decoded means the write was applied but can't be
// shown. An API error response wasn't applied. Errors before a response are
// marked in do.
func unconfirmed(err error, responded bool) error {
	var already *UnconfirmedError
	var apiErr *APIError
	switch {
	case err == nil, !responded, errors.As(err, &already), errors.As(err, &apiErr):
		return err
	}
	return &UnconfirmedError{Err: err, Accepted: true} // any other status is an *APIError
}

// retryWait reports whether a response earns a read's one retry, and how long
// to wait before it: a GET, a 429, and a Retry-After within the limit.
func (c *Client) retryWait(method string, resp *http.Response) (time.Duration, bool) {
	if c.readRetry == nil || method != http.MethodGet || resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	secs, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	if !ok || secs > int(c.readRetry.maxWait/time.Second) { // compare in seconds: a huge value would overflow a Duration
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// MaxResponseBytes is the most a response body may hold, as decompressed:
// far more than a page of any Platform API list, and little enough that a
// broken server or proxy can't exhaust memory.
const MaxResponseBytes = 64 << 20

// ResponseTooLargeError is a 2xx response whose body went past
// MaxResponseBytes; reading stopped there.
type ResponseTooLargeError struct {
	Limit int64
}

func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("cloud: response larger than %d bytes", e.Limit)
}

// DecodeError is a 2xx response whose body arrived but isn't the JSON
// expected: malformed, cut short by the server, or of another shape. The API
// answered, so it isn't a network failure; an error while the body was still
// arriving isn't a DecodeError.
type DecodeError struct {
	Err error
}

func (e *DecodeError) Error() string {
	return "cloud: decode response: " + e.Err.Error()
}

func (e *DecodeError) Unwrap() error {
	return e.Err
}

// IncompleteListError is a list whose paging stopped before its last page. A
// list call returns it rather than the rows it has, so a list is never short.
// Next is the `next` link that stopped it, as the API sent it, so a report of
// the failure has the evidence; it never holds the API key, which goes in a
// header.
type IncompleteListError struct {
	Reason string
	Next   string
}

func (e *IncompleteListError) Error() string {
	if e.Next == "" {
		return "cloud: incomplete list: " + e.Reason
	}
	return fmt.Sprintf("cloud: incomplete list: %s (next: %q)", e.Reason, e.Next) // quoted: it comes from the server
}

// nextPageURL returns the URL of the page a `next` link points to: the list's
// own path and query, with the link's query parameters (offset or page
// number) set over it, so the caller's filters stay even if a link drops one.
// The API builds `next` from its internal route (/api/core/public/v2/…), which
// is not served on the public host, so only the link's query is used: the
// request goes to the list's own scheme and host, whatever the link names, and
// the API key never leaves the configured API URL. ok is false when the link
// is unparseable.
func (c *Client) nextPageURL(listURL, next string) (string, bool) {
	link, err := url.Parse(next)
	if err != nil {
		return "", false
	}
	u, err := url.Parse(listURL)
	if err != nil {
		return "", false
	}
	q := u.Query()
	for k, v := range link.Query() {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String(), true
}

// sameOrigin reports whether two URLs share scheme and host[:port].
func sameOrigin(a, b string) bool {
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	return ea == nil && eb == nil && ua.Scheme == ub.Scheme && ua.Host == ub.Host
}

// parseAPIError turns a non-2xx response into an *APIError, reading the
// {"error": {...}} envelope and falling back to the raw body when absent.
func parseAPIError(resp *http.Response) error {
	retry := retryAfterSeconds(resp.Header.Get("Retry-After"), time.Now())
	location := resp.Header.Get("Location")
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil {
		return &APIError{Status: resp.StatusCode, Message: resp.Status, RetryAfter: retry, Location: location}
	}
	var env struct {
		Error APIError `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && (env.Error.Code != "" || env.Error.Message != "") {
		env.Error.Status = resp.StatusCode
		env.Error.RetryAfter = retry
		env.Error.Location = location
		return &env.Error
	}
	return &APIError{
		Status:     resp.StatusCode,
		Message:    strings.TrimSpace(string(raw)),
		RetryAfter: retry,
		NoEnvelope: true,
		NonJSON:    !json.Valid(raw),
		Location:   location,
	}
}

// retryAfterSeconds reads a Retry-After header — delay-seconds or an HTTP
// date — as whole seconds from now; 0 when absent, past or unparseable.
func retryAfterSeconds(header string, now time.Time) int {
	secs, _ := parseRetryAfter(header, now)
	return secs
}

// parseRetryAfter reads a Retry-After header — delay-seconds or an HTTP date —
// as whole seconds from now; ok is false when it's absent or unparseable.
func parseRetryAfter(header string, now time.Time) (secs int, ok bool) {
	header = strings.TrimSpace(header)
	if secs, err := strconv.Atoi(header); err == nil {
		return max(secs, 0), true
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(int(math.Ceil(at.Sub(now).Seconds())), 0), true
	}
	return 0, false
}

// reportRequest passes a finished request to the WithRequestLog callback.
func (c *Client) reportRequest(req *http.Request, status int, start time.Time) {
	if c.logRequest == nil {
		return
	}
	c.callbacks.Lock()
	defer c.callbacks.Unlock()
	c.logRequest(RequestLog{
		Method:   req.Method,
		Path:     req.URL.RequestURI(),
		Status:   status,
		Duration: time.Since(start),
	})
}

// UnsafePathError is a request the client refused to send because an id
// changed its path: an escaped / or \, or a . or .. segment. The API decodes
// an escaped / and resolves .., so such an id would reach another resource:
// ND-1/../../projects/PR-1 is a project. The CLI checks ids first; this keeps
// one that slips past from being sent. It carries no part of the path, which
// may hold whatever was typed as the id.
type UnsafePathError struct{}

func (*UnsafePathError) Error() string {
	return "cloud: refused a request whose path an id would change"
}

// unsafePath reports whether a request's path has an escaped / or \, or a .
// or .. segment.
func unsafePath(u *url.URL) bool {
	escaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") {
		return true
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}
