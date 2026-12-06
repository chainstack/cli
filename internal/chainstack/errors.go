// Package chainstack holds the chainstack binary's contract: its config file
// and contexts, its output formats, and its errors and exit codes. Commands
// live in cmd/chainstack; this package has no cobra.
package chainstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/chainstack/cli/internal/cloudapi"
)

// Exit codes. 4 matches gh; 3 is left unused. 130 is what a shell reports
// for a process Ctrl-C ended.
const (
	ExitOK          = 0
	ExitInvalid     = 1   // the caller must fix something
	ExitTransient   = 2   // system or transient; reads are safe to retry
	ExitAuth        = 4   // needs a valid API key
	ExitInterrupted = 130 // Ctrl-C, or SIGTERM, stopped it
)

// Error codes. The API's own codes pass through; these are the ones the CLI
// sets itself, or falls back to when a response carries no code.
const (
	CodeInvalid              = "invalid"
	CodeNetworkError         = "network_error"
	CodeTimeout              = "timeout"
	CodeNotAuthenticated     = "not_authenticated"
	CodeAuthenticationFailed = "authentication_failed"
	CodePermissionDenied     = "permission_denied"
	CodeNotFound             = "not_found"
	CodeMethodNotAllowed     = "method_not_allowed"
	CodeUnsupportedMedia     = "unsupported_media_type"
	CodeThrottled            = "throttled"
	CodeServerError          = "server_error"
	CodeWriteError           = "write_error"
	CodeIncompleteList       = "incomplete_list"
	CodeDuplicate            = "duplicate"
	CodeCancelled            = "cancelled"
	CodeProtected            = "protected"
	CodeNodeFailed           = "node_failed"
	CodeInterrupted          = "interrupted"
	CodeResponseTooLarge     = "response_too_large"
)

// OutcomeUnknown is a write whose result couldn't be confirmed.
const OutcomeUnknown = "unknown"

// Error is a failure as the CLI reports it: one per run, on stderr.
type Error struct {
	Err        error
	Fields     map[string][]string
	Code       string
	Message    string
	Hint       string // names the fix: the flag to pass or the command to run
	Detail     string // raw non-JSON response body, shown only with --verbose
	Status     int    // HTTP status, 0 when the API wasn't reached
	RetryAfter int    // seconds, on 429
	Outcome    string // "unknown" when a write's result couldn't be confirmed
	ResourceID string // the resource the failure is about, when one exists
	Exit       int
}

func (e *Error) Error() string {
	return e.Message
}

func (e *Error) Unwrap() error {
	return e.Err
}

// Invalid is a problem the caller fixes: a bad flag, argument or input.
func Invalid(message, hint string) *Error {
	return &Error{Code: CodeInvalid, Message: message, Hint: hint, Exit: ExitInvalid}
}

// UnknownField is the error for a --fields entry the result doesn't have. It
// names the entry by its position, not its text: what was typed there may be
// an API key. position counts from 0.
func UnknownField(position int, available []string) *Error {
	return Invalid(fmt.Sprintf("unknown field in --fields (entry %d)", position+1),
		"Available fields: "+strings.Join(available, ", ")+".")
}

// NotLoggedIn is the failure for a command that needs a key and has none.
func NotLoggedIn() *Error {
	return &Error{
		Code: CodeNotAuthenticated, Message: "no API key",
		Hint: "Run `chainstack auth login`, or set CHAINSTACK_API_KEY.", Exit: ExitAuth,
	}
}

// AsError returns err as an *Error. Errors the CLI didn't classify — cobra's
// unknown commands and argument checks among them — are the caller's to fix.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: CodeInvalid, Message: err.Error(), Exit: ExitInvalid, Err: err}
}

// FromAPI classifies a cloudapi call's error: an API error by its status and
// code, a list that stopped paging early as incomplete_list, a response body
// that isn't the JSON expected as server_error, anything else as a timeout or
// a network failure.
func FromAPI(err error) *Error {
	var classified *Error
	if errors.As(err, &classified) { // the CLI's own, such as a node it couldn't read
		return classified
	}
	var incomplete *cloudapi.IncompleteListError
	if errors.As(err, &incomplete) {
		message := "the list couldn't be fetched completely: " + incomplete.Reason
		if incomplete.Next != "" {
			message += fmt.Sprintf(" (next: %q)", incomplete.Next) // quoted: it comes from the server
		}
		return &Error{Code: CodeIncompleteList, Message: message, Hint: "Run the command again.", Exit: ExitTransient, Err: err}
	}
	var unsafe *cloudapi.UnsafePathError
	if errors.As(err, &unsafe) {
		return &Error{
			Code: CodeInvalid, Message: "the request's path has an escaped / or \\, or a . or .. segment, so nothing was sent",
			Hint: "Pass ids as chainstack lists them, only letters, digits and -, and check CHAINSTACK_API_URL.",
			Exit: ExitInvalid, Err: err,
		}
	}
	var redirect *cloudapi.RedirectError
	if errors.As(err, &redirect) {
		return &Error{
			Code:    CodeNetworkError,
			Message: fmt.Sprintf("the API URL redirected to %s, which chainstack doesn't follow, so the API key isn't sent there", redirect.To),
			Hint:    checkAPIURL, Detail: err.Error(), Exit: ExitTransient, Err: err,
		}
	}
	var tooLarge *cloudapi.ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return &Error{
			Code:    CodeResponseTooLarge,
			Message: fmt.Sprintf("the Chainstack API's response was larger than %d MiB, so chainstack stopped reading it", tooLarge.Limit>>20),
			Hint:    "Run the command again shortly. If it happens again, check CHAINSTACK_API_URL, if it's set.",
			Exit:    ExitTransient, Err: err,
		}
	}
	var apiErr *cloudapi.APIError
	if !errors.As(err, &apiErr) {
		if isUnreadable(err) {
			return unreadable(err)
		}
		if isTimeout(err) {
			return &Error{
				Code: CodeTimeout, Message: "the request to the Chainstack API timed out",
				Hint: "Run the command again.", Exit: ExitTransient, Err: err,
			}
		}
		return networkError(err)
	}

	e := &Error{
		Code:    apiErr.Code,
		Status:  apiErr.Status,
		Message: apiErr.Message,
		Fields:  apiErr.Fields,
		Exit:    exitForStatus(apiErr.Status),
		Err:     err,
	}
	if e.Code == "" || apiErr.NonJSON {
		e.Code = codeForStatus(apiErr.Status)
	}
	switch {
	case apiErr.Status >= http.StatusMultipleChoices && apiErr.Status < http.StatusBadRequest:
		e.Message = redirected(apiErr)
		e.Hint = checkAPIURL
	case apiErr.NonJSON:
		e.Message = fmt.Sprintf("non-JSON response (HTTP %d)", apiErr.Status)
		e.Detail = truncate(apiErr.Message, 500)
	case apiErr.NoEnvelope:
		// JSON, but not the API's error envelope — e.g. {"detail": "Not found."}
		// or {"name": ["This field is required."]} from a framework default. Use
		// its detail or its fields, never the raw JSON.
		e.Message = detailOf(apiErr.Message)
		e.Fields = fieldsOf(apiErr.Message)
		e.Detail = truncate(apiErr.Message, 500)
	}
	if e.Message == "" {
		e.Message = messageForStatus(apiErr.Status)
	}
	switch {
	case apiErr.Status == http.StatusTooManyRequests:
		e.RetryAfter = apiErr.RetryAfter
		e.Hint = "Wait a minute, then run the command again."
		if apiErr.RetryAfter > 0 {
			e.Hint = fmt.Sprintf("Wait %d %s, then run the command again.", apiErr.RetryAfter, plural(apiErr.RetryAfter, "second", "seconds"))
		}
	case apiErr.Status >= http.StatusInternalServerError:
		e.Hint = "Run the command again shortly."
	}
	return e
}

// networkError says in plain words why the API couldn't be reached. The raw
// error, with its URL, shows with --verbose.
func networkError(err error) *Error {
	where := "the Chainstack API"
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if u, parseErr := url.Parse(urlErr.URL); parseErr == nil && u.Host != "" {
			where = u.Scheme + "://" + u.Host
		}
	}
	message := "could not reach " + where
	hint := "Check your network connection, then run the command again."
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr):
		message += ": its host name didn't resolve"
		hint = "Check your network connection and that URL, then run the command again."
	case errors.Is(err, errConnRefused):
		message += ": nothing accepted the connection"
		hint = "Check your network connection and that URL, then run the command again."
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, errConnReset):
		message = "the connection to " + where + " closed before its answer was complete"
	}
	return &Error{Code: CodeNetworkError, Message: message, Hint: hint, Detail: err.Error(), Exit: ExitTransient, Err: err}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// checkAPIURL is the hint for an answer that only a wrong API URL explains.
const checkAPIURL = "Check CHAINSTACK_API_URL, if it's set; otherwise the API URL is " + DefaultAPIURL + "."

// redirected says a 3xx answer wasn't followed — only a write ends on one —
// and where it led. Whether the change was made is the write's to say: see
// writeError.
func redirected(apiErr *cloudapi.APIError) string {
	to := ""
	if u, err := url.Parse(apiErr.Location); err == nil && u.Host != "" {
		to = " to " + u.Scheme + "://" + u.Host
	}
	return fmt.Sprintf("the API answered HTTP %d, a redirect%s, which chainstack doesn't follow for a change", apiErr.Status, to)
}

func exitForStatus(status int) int {
	switch {
	case status == http.StatusUnauthorized:
		return ExitAuth
	case status == http.StatusTooManyRequests, status >= http.StatusInternalServerError:
		return ExitTransient
	default:
		return ExitInvalid
	}
}

// codeForStatus is the code for a response that carried none — a gateway
// page, or an error body without the API's envelope.
func codeForStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return CodeAuthenticationFailed
	case http.StatusForbidden:
		return CodePermissionDenied
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusMethodNotAllowed:
		return CodeMethodNotAllowed
	case http.StatusUnsupportedMediaType:
		return CodeUnsupportedMedia
	case http.StatusTooManyRequests:
		return CodeThrottled
	}
	if status >= http.StatusInternalServerError {
		return CodeServerError
	}
	return CodeInvalid
}

func messageForStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "the API key was rejected"
	case http.StatusForbidden:
		return "the API key isn't allowed to do this"
	case http.StatusNotFound:
		return "not found in your organization"
	case http.StatusTooManyRequests:
		return "too many requests"
	}
	if status >= http.StatusInternalServerError {
		return "the Chainstack API had an error"
	}
	return "the Chainstack API rejected the request"
}

// detailOf reads a string "detail" from a JSON error body, or "" without one.
func detailOf(body string) string {
	var parsed struct {
		Detail any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return ""
	}
	detail, ok := parsed.Detail.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(detail)
}

// fieldsOf reads a validation body without the API's envelope — each field
// with its reasons, as {"name": ["This field is required."]} — or nil for any
// other shape. A reason may be a single string, and "detail" isn't a field.
func fieldsOf(body string) map[string][]string {
	var parsed map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &parsed) != nil {
		return nil
	}
	fields := map[string][]string{}
	for field, raw := range parsed {
		var reasons []string
		var reason string
		switch {
		case field == "detail":
		case json.Unmarshal(raw, &reasons) == nil && len(reasons) > 0:
			fields[field] = reasons
		case json.Unmarshal(raw, &reason) == nil && reason != "":
			fields[field] = []string{reason}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// isUnreadable reports a 2xx response whose body isn't the JSON expected:
// malformed, cut short, or of the wrong shape. The API answered, so it isn't
// a network failure — unlike a connection cut before the response arrived.
func isUnreadable(err error) bool {
	var decodeErr *cloudapi.DecodeError
	return errors.As(err, &decodeErr)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}
