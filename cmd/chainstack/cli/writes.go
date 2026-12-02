package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// writeOptions are the flags every write has.
type writeOptions struct {
	dryRun bool
	yes    bool
}

func addDryRunFlag(cmd *cobra.Command, opts *writeOptions) {
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false,
		"run the read-only checks and print the request and the organization it would change, sending nothing (default: off)")
}

// addYesFlag is for the writes that ask before they run: deletes, and
// deactivating access rules.
func addYesFlag(cmd *cobra.Command, opts *writeOptions) {
	cmd.Flags().BoolVar(&opts.yes, "yes", false,
		"don't ask for confirmation; required outside a terminal (default: ask in a terminal)")
}

// check is one read-only check a write runs before sending: pass, fail or
// info. A failing check carries the error the write exits with.
type check struct {
	name, result, detail string
	err                  *chainstack.Error
}

func passed(name, detail string) check { return check{name: name, result: "pass", detail: detail} }

func info(name, detail string) check { return check{name: name, result: "info", detail: detail} }

func failed(name string, err *chainstack.Error) check {
	return check{name: name, result: "fail", detail: err.Message, err: err}
}

// firstFailure is the error of the first failing check, or nil.
func firstFailure(checks []check) error {
	for _, c := range checks {
		if c.err != nil {
			return c.err
		}
	}
	return nil
}

// printDryRun prints what a write would send and its checks, then returns
// the first failing check's error, so the exit code is the one the write
// would have had. It names the organization the write would change, read as
// auth status reads it with the key the checks used: a key from
// CHAINSTACK_API_KEY can belong to another one than the stored key. If that
// read fails, the plan shows the organization as null, and when every check
// passed the read's error stands, so a plan without a target is never a
// success. --fields doesn't apply: a dry run has its own shape.
func (a *app) printDryRun(cmd *cobra.Command, current chainstack.Context, method, path string, body any, checks []check) error {
	var orgErr error
	organization := chainstack.NewObject().Set("id", nil).Set("name", nil)
	orgLabel := "unknown: it couldn't be read"
	org, err := a.client(current.APIURL, current.APIKey).GetOrganizationV2(cmd.Context())
	var o cloudapi.Organization
	switch {
	case err != nil:
		orgErr = apiError(err, current)
	case json.Unmarshal(org, &o) == nil && o.ID != "": // null and {} decode without an error
		organization.Set("id", o.ID).Set("name", nonEmpty(o.Name))
		orgLabel = organizationLabel(org)
	default:
		orgErr = &chainstack.Error{
			Code: chainstack.CodeServerError, Message: "the Chainstack API sent an organization the CLI can't read",
			Hint: "Run the command again shortly.", Exit: chainstack.ExitTransient,
		}
	}
	request := chainstack.NewObject().Set("method", method).Set("path", path)
	if body != nil {
		request.Set("body", body)
	}
	results := make([]*chainstack.Object, 0, len(checks))
	rows := []chainstack.Row{
		{Field: "organization", Label: "ORGANIZATION", Value: orgLabel},
		{Field: "request", Label: "REQUEST", Value: method + " " + path},
	}
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the request body: %w", err)
		}
		rows = append(rows, chainstack.Row{Field: "body", Label: "BODY", Value: string(encoded)})
	}
	for _, c := range checks {
		results = append(results, chainstack.NewObject().Set("name", c.name).Set("result", c.result).Set("detail", c.detail))
		rows = append(rows, chainstack.Row{Field: "checks", Label: "CHECK " + c.name, Value: c.result + ": " + c.detail})
	}
	plan := chainstack.NewObject().Set("dry_run", true).Set("organization", organization).
		Set("request", request).Set("checks", results)
	printer := *a.printer()
	printer.Fields = nil
	if err := printer.Resource(plan, rows); err != nil {
		return err
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	return orgErr
}

// confirm asks before a destructive write. In a terminal it prompts, and any
// answer but y or yes cancels; elsewhere it needs --yes.
func (a *app) confirm(ctx context.Context, question string, yes bool) error {
	if yes {
		return nil
	}
	if !a.io.InTTY || !a.io.ErrTTY {
		return chainstack.Invalid("this needs confirmation, and there's no terminal to ask in",
			"Pass --yes to confirm.")
	}
	if err := a.printer().Prompt(question + " [y/N] "); err != nil {
		return fmt.Errorf("ask for confirmation: %w", err)
	}
	answer, err := readAnswer(ctx, func() (string, error) { return bufio.NewReader(a.io.In).ReadString('\n') })
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(a.io.Err) //nolint:errcheck // ends the prompt's line
		return &chainstack.Error{Code: chainstack.CodeInterrupted, Message: "interrupted; nothing was changed", Exit: chainstack.ExitInterrupted}
	}
	if err != nil && answer == "" { // no answer at all, as at end of input: no
		answer = "n"
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	return &chainstack.Error{Code: chainstack.CodeCancelled, Message: "cancelled; nothing was changed", Exit: chainstack.ExitInvalid}
}

// readAnswer reads a person's answer at a prompt, giving up when Ctrl-C stops
// the run: a read from a terminal can't be cancelled, so it's left behind.
func readAnswer(ctx context.Context, read func() (string, error)) (string, error) {
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		text, err := read()
		got <- answer{text, err}
	}()
	select {
	case ans := <-got:
		return ans.text, ans.err
	case <-ctx.Done():
		return "", context.Canceled
	}
}

// checkWriteFields fails, before anything is sent, when --fields names a field
// the write's result won't have.
func (a *app) checkWriteFields(fields ...string) error {
	for i, field := range a.printer().Fields {
		if !slices.Contains(fields, field) {
			return chainstack.UnknownField(i, fields)
		}
	}
	return nil
}

// printWritten prints a resource a write returned. --fields was checked
// against the fields it can have; one the API left out shows as null.
func (a *app) printWritten(raw json.RawMessage, columns []chainstack.Column) error {
	obj, err := chainstack.ObjectFromJSON(raw)
	if err != nil {
		return err
	}
	chainstack.WithoutPersonalData(obj)
	for _, field := range a.printer().Fields {
		if _, ok := obj.Get(field); !ok {
			obj.Set(field, nil)
		}
	}
	return a.printer().Resource(obj, chainstack.RowsFor(obj, columns))
}

// printDeleted prints what a delete removed, since the API returns nothing:
// kind for JSON, as in AccessRule, and noun for people, as in access rule.
func (a *app) printDeleted(kind, noun, id string) error {
	deleted := chainstack.NewObject().Set("kind", kind).Set("id", id)
	return a.printer().Resource(chainstack.NewObject().Set("deleted", deleted), []chainstack.Row{
		{Field: "deleted", Label: "DELETED", Value: noun + " " + id},
	})
}

// writeError is apiError for a write: one the API may have applied — sent,
// but no full response, or any 5xx answer, since a server error can come
// after the change was committed — is exit 2 with outcome unknown, naming the
// resource and how to check it, never a hint to run it again.
func writeError(err error, current chainstack.Context, resourceID, check string) *chainstack.Error {
	e := apiError(err, current)
	var sent *cloudapi.UnconfirmedError
	if e.Status >= http.StatusMultipleChoices && e.Status < http.StatusBadRequest && e.Status != http.StatusSeeOther {
		// 301 and 302 (a slash or sign-in redirect), 307 and 308 (repeat it
		// there): the request wasn't processed.
		e.Message += ", so it wasn't made"
		return e
	}
	if !errors.As(err, &sent) && e.Status < http.StatusInternalServerError && e.Status != http.StatusSeeOther {
		return e
	}
	e.Outcome = chainstack.OutcomeUnknown
	e.ResourceID = resourceID
	e.Exit = chainstack.ExitTransient
	if sent != nil && sent.Accepted {
		e.Detail = sent.Error()
		e.Message = "the API accepted the change, but its answer couldn't be read"
		e.Hint = "Run `" + check + "` to see it; don't run this again."
		if errors.Is(err, context.Canceled) { // Ctrl-C
			e.Code, e.Exit = chainstack.CodeInterrupted, chainstack.ExitInterrupted
			e.Message = "interrupted after the API accepted the change, before its answer was read"
		}
		return e
	}
	switch {
	case sent != nil: // the cause, which names the URL, shows with --verbose
		e.Detail = sent.Error()
		e.Message = "the request was sent, but its answer didn't arrive"
		if e.Code == chainstack.CodeTimeout {
			e.Message = "the request was sent, but its answer didn't arrive in time"
		}
	case e.Status == http.StatusSeeOther: // "see other": usually sent after the change was made
		e.Message += "; it usually comes after the change is made"
	default:
		e.Message = fmt.Sprintf("the request was sent, and the API answered HTTP %d", e.Status)
	}
	e.Message += "; the change may or may not have been made"
	e.Hint = "Run `" + check + "` to see whether it was, before running this again."
	if sent != nil && errors.Is(err, context.Canceled) { // Ctrl-C
		e.Code, e.Exit = chainstack.CodeInterrupted, chainstack.ExitInterrupted
		e.Message = "interrupted after the request was sent, before its answer arrived; the change may or may not have been made"
	}
	return e
}

// waitThenCheck is the hint for a create whose outcome isn't known and that
// nothing found yet: check later, not now. The API can take minutes to finish
// a create, so a list read at once can miss one that is still coming, and a
// create run again on that would make a second.
func waitThenCheck(check string) string {
	return "Wait a few minutes, then run `" + check + "` to see whether it was made, before running this " +
		"again: the API can take minutes to finish a create."
}

// interruptedSearch is a create's error when Ctrl-C ended the search for what
// it may have made: exit 130. An accepted create keeps its answer — it was
// made, don't run it again. Otherwise whether it was made isn't known. Ids that
// had appeared with the name are named, and the hint says to check them now and
// not to run create again; with none, it says to wait, then check.
func interruptedSearch(e *chainstack.Error, err error, kind, check string, ids []string) *chainstack.Error {
	e.Code, e.Exit = chainstack.CodeInterrupted, chainstack.ExitInterrupted
	if accepted(err) {
		return e
	}
	e.Message += "; interrupted while looking for the " + kind + ", so whether it was made isn't known"
	e.Hint = waitThenCheck(check)
	switch {
	case len(ids) == 1:
		e.ResourceID = ids[0]
		e.Message += fmt.Sprintf("; %s %s had appeared with the name, probably this one", kind, ids[0])
		e.Hint = fmt.Sprintf("Run `chainstack %ss get %s` to check it. Don't run create again.", kind, shellQuote(ids[0]))
	case len(ids) > 1:
		e.Message += fmt.Sprintf("; %d %ss had appeared with the name: %s", len(ids), kind, strings.Join(ids, ", "))
		e.Hint = "Run `" + check + "` to check them. Don't run create again."
	}
	return e
}

// interruptedBeforeLooking is a create's error when Ctrl-C came before the
// search could start, such as while an error's body was read: exit 130.
func interruptedBeforeLooking(e *chainstack.Error, err error, check string) *chainstack.Error {
	if e.Code != chainstack.CodeInterrupted {
		e.Message += "; interrupted before it could be looked for"
	}
	e.Code, e.Exit = chainstack.CodeInterrupted, chainstack.ExitInterrupted
	if !accepted(err) {
		e.Hint = waitThenCheck(check)
	}
	return e
}

// interruptedReturning is the error for Ctrl-C while a create read back the
// resource it found with the name: it exists, so the hint is to look at it.
// After a create the API didn't confirm, the outcome stays unknown, as the
// create's own error says; before one, nothing was sent.
func interruptedReturning(kind, id string, unconfirmed bool) *chainstack.Error {
	e := &chainstack.Error{
		Code: chainstack.CodeInterrupted, Exit: chainstack.ExitInterrupted, ResourceID: id,
		Message: fmt.Sprintf("interrupted while reading %s %s, which has the name", kind, id),
		Hint:    fmt.Sprintf("Run `chainstack %ss get %s` to see it; don't run create again.", kind, shellQuote(id)),
	}
	if unconfirmed {
		e.Outcome = chainstack.OutcomeUnknown
		e.Message = fmt.Sprintf("interrupted while reading %s %s, which appeared after a create the API didn't confirm",
			kind, id)
	}
	return e
}

// accepted reports whether a write failed only in its answer: a 2xx arrived,
// so the API made the change, but the answer couldn't be read.
func accepted(err error) bool {
	var sent *cloudapi.UnconfirmedError
	return errors.As(err, &sent) && sent.Accepted
}

// sentOrUnreadable makes a write's 2xx answer without a resource in it — an
// empty body, null, an object with no id — an unconfirmed write: it was
// applied, but there's nothing to show or name, so it goes the way of one
// whose answer never came.
func sentOrUnreadable(raw json.RawMessage, err error) error {
	if err != nil {
		return err
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' || idOf(raw) == "" {
		return &cloudapi.UnconfirmedError{Err: errors.New("the API's answer had no resource in it"), Accepted: true}
	}
	return nil
}

// idPattern is what every Platform id is made of: letters, digits and -, as
// in ND-123-456-789, PR-123-456 or CC-0016.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// cleanID trims an id, as it's used from then on, and refuses anything but
// letters, digits and -, before any request: a / or .. in an id would change
// the request's path, and the API resolves an escaped one, so it would reach
// another resource. The message doesn't repeat the id: what was typed there
// may be an API key. list is the command that lists the ids, for the hint.
func cleanID(kind, list string, id *string) error {
	*id = strings.TrimSpace(*id)
	hint := fmt.Sprintf("Pass a %s id, as listed by `%s`.", kind, list)
	switch {
	case *id == "":
		return chainstack.Invalid(fmt.Sprintf("the %s id is empty", kind), hint)
	case !idPattern.MatchString(*id):
		return chainstack.Invalid(fmt.Sprintf(
			"the %s id has characters an id doesn't have, so nothing was sent: an id has only letters, digits and -", kind), hint)
	}
	return nil
}

// madeButNotShown is a failure to show what a write made, such as stdout
// failing: the write happened, so running the command again would repeat it.
func madeButNotShown(err error, what, id, check string) error {
	e := chainstack.AsError(err)
	e.ResourceID = id
	e.Message = fmt.Sprintf("%s, but it couldn't be shown: %s", what, e.Message)
	e.Hint = "Don't run the command again. Run `" + check + "` to see it."
	return e
}

// shellQuote quotes a value for a hint someone may paste into a shell: plain
// ids and names as they are, anything else in single quotes, so $(…) and
// backticks stay text.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-_.:/@+=", r)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// nonEmpty is s, or nil for an empty string, so JSON shows null.
func nonEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
