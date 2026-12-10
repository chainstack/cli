package chainstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	yamlv2 "gopkg.in/yaml.v2"

	"github.com/chainstack/cli/internal/cloudapi"
)

// Schema labels every JSON and YAML result, so a program can tell which output
// contract it's reading. Its major version is the CLI's.
const Schema = "chainstack/v1"

// EnvOutput overrides the output format when --output isn't passed.
const EnvOutput = "CHAINSTACK_OUTPUT"

// Format is an output format.
type Format string

// Output formats.
const (
	FormatTable    Format = "table"
	FormatJSON     Format = "json"
	FormatYAML     Format = "yaml"
	FormatMarkdown Format = "markdown"
)

// Formats lists the valid output formats, for help text and completion.
var Formats = []string{string(FormatTable), string(FormatJSON), string(FormatYAML), string(FormatMarkdown)}

// ResolveFormat picks the output format: --output, then CHAINSTACK_OUTPUT, then
// a table when stdout is a terminal and JSON otherwise. On an unknown value it
// returns the default as well as the error, so the error itself can be printed.
func ResolveFormat(flag, env string, stdoutTTY bool) (Format, error) {
	fallback := DefaultFormat(stdoutTTY)
	sources := []struct{ value, name string }{{flag, "--output"}, {env, EnvOutput}}
	for _, src := range sources {
		value := strings.ToLower(strings.TrimSpace(src.value))
		if value == "" {
			continue
		}
		if !slices.Contains(Formats, value) {
			hint := "Use one of: " + strings.Join(Formats, ", ") + "."
			if bare := strings.TrimLeft(value, "-"); bare != value && slices.Contains(Formats, bare) {
				hint = fmt.Sprintf("Use %s, without the dashes.", bare)
				if src.name == "--output" {
					hint = fmt.Sprintf("Pass -o %s, without the dashes.", bare)
				}
			}
			return fallback, Invalid("unknown output format in "+src.name, hint)
		}
		return Format(value), nil
	}
	return fallback, nil
}

// DefaultFormat is a table when stdout is a terminal, JSON otherwise.
func DefaultFormat(stdoutTTY bool) Format {
	if stdoutTTY {
		return FormatTable
	}
	return FormatJSON
}

// Object is a JSON object that keeps its keys in the order they were set.
type Object struct {
	values map[string]any
	keys   []string
}

// NewObject returns an empty Object.
func NewObject() *Object {
	return &Object{values: map[string]any{}}
}

// Set adds or replaces a key and returns the Object, for chaining.
func (o *Object) Set(key string, value any) *Object {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
	return o
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	return slices.Clone(o.keys)
}

// MarshalJSON writes the keys in order, without escaping HTML characters, so
// URLs keep their '&'.
func (o *Object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeJSON(&buf, key); err != nil {
			return nil, err
		}
		buf.WriteByte(':')
		if err := encodeJSON(&buf, o.values[key]); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// selectFields keeps only the given keys, in the order given. A key the
// Object doesn't have is an error that lists the ones it does.
func (o *Object) selectFields(fields []string) (*Object, error) {
	selected := NewObject()
	for i, field := range fields {
		value, ok := o.values[field]
		if !ok {
			return nil, UnknownField(i, o.keys)
		}
		selected.Set(field, value)
	}
	return selected, nil
}

// Row is one line of a single resource's table: the result field it shows,
// the label for the table, and the display value.
type Row struct {
	Field  string
	Label  string
	Value  string
	Hidden bool // left out unless --fields names it
}

// Printer writes results to stdout and messages and errors to stderr, in the
// formats the global flags chose. With JSON or YAML output, stderr is JSON
// lines: each line one {"warning"}, {"request"} or {"error"} object, so a
// program can parse all of it.
type Printer struct {
	Out          io.Writer
	Err          io.Writer
	console      *console
	status       *statusLine
	Format       Format
	Fields       []string
	Indent       bool // indent JSON results: stdout is a terminal
	Notices      bool // print success notices: stderr is a terminal
	ProgressLine bool // show progress on stderr: a terminal that can erase a line
	Verbose      bool
}

// NewPrinter returns a Printer; color applies to stderr messages only.
func NewPrinter(out, errOut io.Writer, format Format, color bool) *Printer {
	status := &statusLine{w: errOut}
	return &Printer{Out: out, Err: status, console: &console{out: status, color: color}, status: status, Format: format}
}

// CheckFields fails when --fields names a key obj doesn't have. Commands that
// change state call it first, so a typo fails before anything changes.
func (p *Printer) CheckFields(obj *Object) error {
	if len(p.Fields) == 0 {
		return nil
	}
	_, err := obj.selectFields(p.Fields)
	return err
}

// Resource prints one resource: obj for JSON and YAML (with the schema label),
// rows for a table or markdown. --fields applies to both.
func (p *Printer) Resource(obj *Object, rows []Row) error {
	p.ProgressDone()
	if len(p.Fields) > 0 {
		selected, err := obj.selectFields(p.Fields)
		if err != nil {
			return err
		}
		obj = selected
		rows = selectRows(rows, p.Fields)
	} else {
		rows = slices.DeleteFunc(slices.Clone(rows), func(r Row) bool { return r.Hidden })
	}
	switch p.Format {
	case FormatJSON:
		return p.writeJSON(p.Out, withSchema(obj), p.Indent)
	case FormatYAML:
		return p.writeYAML(withSchema(obj))
	case FormatMarkdown:
		return writeOut(p.Out, markdownRows(rows))
	default:
		return writeOut(p.Out, tableRows(rows))
	}
}

// Error prints a failure: one {"error": …} line when the output format is JSON
// or YAML, text otherwise. The raw response body shows only with --verbose.
func (p *Printer) Error(e *Error) {
	if p.jsonStderr() {
		obj := errorObject(e)
		if p.Verbose && e.Detail != "" {
			obj.Set("detail", e.Detail)
		}
		p.stderrLine(NewObject().Set("error", obj))
		return
	}
	p.console.Error("%s", terminalSafe(e.Message))
	for _, field := range slices.Sorted(maps.Keys(e.Fields)) {
		for _, reason := range e.Fields[field] {
			fprintf(p.Err, "  %s: %s\n", terminalSafe(field), terminalSafe(reason))
		}
	}
	if e.Hint != "" {
		fprintf(p.Err, "  %s\n", terminalSafe(e.Hint))
	}
	if p.Verbose && e.Detail != "" {
		fprintf(p.Err, "Response body: %s\n", terminalSafe(e.Detail))
	}
}

// Info prints a note on stderr with table or markdown output, as a list's "No
// … found" is; with JSON or YAML output the result says it all.
func (p *Printer) Info(format string, args ...any) {
	if !p.jsonStderr() {
		p.console.Info("%s", terminalSafe(fmt.Sprintf(format, args...)))
	}
}

// Success prints a success notice on stderr, only when a person is watching a
// table or markdown; with JSON or YAML output the result says it all.
func (p *Printer) Success(format string, args ...any) {
	if p.Notices && !p.jsonStderr() {
		p.console.Success("%s", terminalSafe(fmt.Sprintf(format, args...)))
	}
}

// Prompt asks a person at a terminal a question on stderr, with no line end,
// made terminal-safe like every other message: the question can carry names
// the API sent.
func (p *Printer) Prompt(question string) error {
	_, err := io.WriteString(p.Err, terminalSafe(question))
	return err
}

// Warning prints a warning on stderr: one {"warning": …} line when the output
// format is JSON or YAML, text otherwise.
func (p *Printer) Warning(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if p.jsonStderr() {
		p.stderrLine(NewObject().Set("warning", NewObject().Set("message", message)))
		return
	}
	p.console.Warning("%s", terminalSafe(message))
}

// Request prints one --verbose line for an HTTP request — method, path,
// status and duration, never headers or bodies — as a {"request": …} line
// when the output format is JSON or YAML.
func (p *Printer) Request(r cloudapi.RequestLog) {
	if !p.Verbose {
		return
	}
	if p.jsonStderr() {
		var status any // null when no response arrived
		if r.Status != 0 {
			status = r.Status
		}
		p.stderrLine(NewObject().Set("request", NewObject().
			Set("method", r.Method).
			Set("path", r.Path).
			Set("status", status).
			Set("duration_ms", r.Duration.Milliseconds())))
		return
	}
	text := "no response"
	if r.Status != 0 {
		text = fmt.Sprint(r.Status)
	}
	fprintf(p.Err, "%s %s → %s (%s)\n", r.Method, r.Path, text, r.Duration.Round(time.Millisecond))
}

// jsonStderr reports whether stderr is JSON lines: the output is JSON or YAML.
func (p *Printer) jsonStderr() bool {
	return p.Format == FormatJSON || p.Format == FormatYAML
}

// stderrLine writes one single-line JSON object to stderr.
func (p *Printer) stderrLine(obj *Object) {
	if err := p.writeJSON(p.Err, obj, false); err != nil {
		return // stderr itself is failing; there's nowhere left to report it
	}
}

func (p *Printer) writeJSON(w io.Writer, v any, indent bool) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	return writeOut(w, jsonTerminalSafe(buf.String()))
}

func (p *Printer) writeYAML(obj *Object) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return fmt.Errorf("encode YAML: %w", err)
	}
	ordered, err := decodeOrdered(json.NewDecoder(bytes.NewReader(data)))
	if err != nil {
		return fmt.Errorf("encode YAML: %w", err)
	}
	out, err := yamlv2.Marshal(ordered)
	if err != nil {
		return fmt.Errorf("encode YAML: %w", err)
	}
	return writeOut(p.Out, string(out))
}

// writeOut writes a result, so a failed write — a full disk, a closed
// descriptor — exits 2 instead of 0.
func writeOut(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s); err != nil {
		return &Error{
			Code: CodeWriteError, Message: fmt.Sprintf("can't write the output: %v", err),
			Hint: "Check where the output goes, then run the command again.", Exit: ExitTransient, Err: err,
		}
	}
	return nil
}

// withSchema puts the CLI's schema label first. A top-level "schema" from the
// API is left out, so it can't replace the label.
func withSchema(obj *Object) *Object {
	labelled := NewObject().Set("schema", Schema)
	for _, key := range obj.keys {
		if key != "schema" {
			labelled.Set(key, obj.values[key])
		}
	}
	return labelled
}

func errorObject(e *Error) *Object {
	obj := NewObject().Set("code", e.Code)
	if e.Status != 0 {
		obj.Set("status", e.Status)
	}
	obj.Set("message", e.Message)
	if e.Hint != "" {
		obj.Set("hint", e.Hint)
	}
	if len(e.Fields) > 0 {
		obj.Set("fields", e.Fields)
	}
	if e.RetryAfter > 0 {
		obj.Set("retry_after", e.RetryAfter)
	}
	if e.Outcome != "" {
		obj.Set("outcome", e.Outcome)
	}
	if e.ResourceID != "" {
		obj.Set("resource_id", e.ResourceID)
	}
	return obj
}

func selectRows(rows []Row, fields []string) []Row {
	selected := make([]Row, 0, len(fields))
	for _, field := range fields {
		for _, row := range rows {
			if row.Field == field {
				selected = append(selected, row)
			}
		}
	}
	return selected
}

// tableRows aligns labels and values in two columns, with no trailing spaces.
func tableRows(rows []Row) string {
	width := 0
	for _, row := range rows {
		width = max(width, utf8.RuneCountInString(terminalSafe(row.Label)))
	}
	var sb strings.Builder
	for _, row := range rows {
		fprintf(&sb, "%-*s  %s\n", width, terminalSafe(row.Label), terminalSafe(row.Value))
	}
	return sb.String()
}

// markdownRows is a two-column markdown table keyed by field name, so an
// agent reading it sees the same names as in JSON and --fields.
func markdownRows(rows []Row) string {
	var sb strings.Builder
	sb.WriteString("| Field | Value |\n|---|---|\n")
	for _, row := range rows {
		fprintf(&sb, "| %s | %s |\n", markdownCell(row.Field), markdownCell(row.Value))
	}
	return sb.String()
}

// markdownCell makes a value safe in a markdown table cell: safe for a
// terminal first, then escaped, so a value can't end its cell and fake a
// column, or turn into a link, an image or HTML.
func markdownCell(s string) string {
	return charRef.ReplaceAllString(markdownEscaper.Replace(terminalSafe(s)), `\$0`)
}

// charRef is a character reference markdown decodes, such as &#x202E;,
// &#8238; or &lt;. It's escaped, so it stays text: decoded, &#x202E; would be
// the right-to-left override terminalSafe escapes when it's raw. An & that
// starts no reference, as in a URL's ?a=1&b=2, stays as it is.
var charRef = regexp.MustCompile(`&(#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});`)

// markdownEscaper backslash-escapes what markdown would act on in a cell:
// a pipe that ends the cell, the brackets of a link or an image, < and > of
// HTML and autolinks, and the marks of emphasis, code and strikethrough. Names
// are written by anyone in the organization, so a name must stay text where
// the table renders: no link to click, no image to load. Parentheses and !
// stay as they are, as in "Prod (EU)": with its brackets escaped, nothing
// makes them a link or an image. So does _: field names and many node names
// are snake_case, and an underscore inside a word never starts emphasis. A
// bare URL still renders as a link, showing where it goes.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "|", `\|`,
	"[", `\[`, "]", `\]`,
	"<", `\<`, ">", `\>`,
	"*", `\*`, "`", "\\`", "~", `\~`,
)

// terminalSafe makes a string safe to show in a terminal. Values come from the
// API, and org members set many of them — project names, origins, emails — so
// a value must not be able to clear the screen, set the window title,
// overwrite a row or reorder what's shown. Invalid UTF-8 becomes U+FFFD, so a
// stray 8-bit control byte can't slip through. Tabs, carriage returns, line
// and paragraph separators become spaces; every other control character (C0,
// DEL, C1) and every bidirectional control is written as a visible escape,
// such as \x1b, so an odd value still shows.
func terminalSafe(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, unsafeRune) {
		return s
	}
	var sb strings.Builder
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		switch {
		case r == '\t' || r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029:
			sb.WriteByte(' ')
		case unsafeRune(r) && r < 0x100:
			fprintf(&sb, `\x%02x`, r)
		case unsafeRune(r):
			fprintf(&sb, `\u%04x`, r)
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// jsonTerminalSafe escapes, as \uXXXX, what JSON allows raw but a terminal
// may act on: DEL, C1 controls, bidirectional controls and line and paragraph
// separators. The encoder already escapes C0 controls, and invalid UTF-8
// becomes \ufffd. Such characters can only sit inside JSON strings, where the
// escape decodes to the same value, so a program reading the JSON sees
// exactly what the API sent.
//
// YAML output is left to its encoder, which escapes C0, DEL and C1 but not
// bidirectional controls: those can reorder what's shown, not control the
// terminal, and YAML can't escape them in an unquoted value.
func jsonTerminalSafe(s string) string {
	if utf8.ValidString(s) && !strings.ContainsFunc(s, jsonUnsafeRune) {
		return s
	}
	var sb strings.Builder
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		if jsonUnsafeRune(r) || r == utf8.RuneError {
			fprintf(&sb, `\u%04x`, r)
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// unsafeRune reports a character a terminal may act on rather than show: a
// control character (C0, DEL, C1), a bidirectional control, or a line or
// paragraph separator, which can start a new line inside a table row.
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || bidiControl(r) || r == 0x2028 || r == 0x2029
}

// jsonUnsafeRune is unsafeRune less C0, which the JSON encoder escapes (and
// whose \n is the JSON's own line end).
func jsonUnsafeRune(r rune) bool {
	return unsafeRune(r) && r >= 0x7F
}

// bidiControl reports a bidirectional mark, embedding, override or isolate,
// which reorders the text shown around it: U+061C, U+200E, U+200F,
// U+202A–U+202E and U+2066–U+2069.
func bidiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

func encodeJSON(buf *bytes.Buffer, v any) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	buf.Truncate(buf.Len() - 1) // Encode appends a newline
	return nil
}

// decodeOrdered reads one JSON value, keeping object keys in order as a
// yamlv2.MapSlice so the YAML output matches the JSON's order.
func decodeOrdered(dec *json.Decoder) (any, error) {
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return decodeOrderedObject(dec)
		}
		return decodeOrderedArray(dec)
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i, nil
		}
		f, err := t.Float64()
		if err != nil {
			return nil, fmt.Errorf("decode JSON number: %w", err)
		}
		return f, nil
	default: // string, bool or nil
		return t, nil
	}
}

func decodeOrderedObject(dec *json.Decoder) (any, error) {
	obj := yamlv2.MapSlice{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode JSON: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errors.New("decode JSON: object key is not a string")
		}
		value, err := decodeOrdered(dec)
		if err != nil {
			return nil, err
		}
		obj = append(obj, yamlv2.MapItem{Key: key, Value: value})
	}
	if _, err := dec.Token(); err != nil { // the closing '}'
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	return obj, nil
}

func decodeOrderedArray(dec *json.Decoder) (any, error) {
	list := []any{}
	for dec.More() {
		value, err := decodeOrdered(dec)
		if err != nil {
			return nil, err
		}
		list = append(list, value)
	}
	if _, err := dec.Token(); err != nil { // the closing ']'
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	return list, nil
}
