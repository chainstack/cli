package chainstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Column is one field of a resource as a table shows it: the field, its label,
// and how to show its value. Format is nil for Display. A Wide column shows in
// a list only with --wide.
type Column struct {
	Field  string
	Label  string
	Format func(any) string
	Wide   bool
	// Hidden leaves the field out of tables and markdown, a list's or a single
	// resource's, unless --fields names it; JSON and YAML keep it.
	Hidden bool
}

// ObjectFromJSON reads an API response object, keeping its keys in the API's
// order and each value as the API sent it.
func ObjectFromJSON(raw json.RawMessage) (*Object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, unreadable(errors.New("not a JSON object"))
	}
	obj := NewObject()
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, unreadable(err)
		}
		key, ok := tok.(string)
		if !ok {
			return nil, unreadable(errors.New("object key is not a string"))
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, unreadable(err)
		}
		obj.Set(key, value)
	}
	if _, err := dec.Token(); err != nil { // the closing '}'
		return nil, unreadable(err)
	}
	return obj, nil
}

// ObjectsFromJSON reads a list of API response objects; see ObjectFromJSON.
func ObjectsFromJSON(raws []json.RawMessage) ([]*Object, error) {
	objects := make([]*Object, 0, len(raws))
	for _, raw := range raws {
		obj, err := ObjectFromJSON(raw)
		if err != nil {
			return nil, err
		}
		objects = append(objects, obj)
	}
	return objects, nil
}

func unreadable(err error) *Error {
	return &Error{
		Code: CodeServerError, Message: "the Chainstack API sent a response the CLI can't read",
		Hint: "Run the command again shortly.", Exit: ExitTransient, Err: err,
	}
}

// Get returns a key's value. A value read from the API is a json.RawMessage.
func (o *Object) Get(key string) (any, bool) {
	value, ok := o.values[key]
	return value, ok
}

// Display shows a value in a table cell: "-" for null or empty, yes or no for
// a boolean, a list's items joined with commas, an object as compact JSON.
func Display(v any) string {
	if raw, ok := v.(json.RawMessage); ok {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var decoded any
		if err := dec.Decode(&decoded); err != nil {
			return string(raw)
		}
		v = decoded
	}
	switch t := v.(type) {
	case nil:
		return "-"
	case string:
		if t == "" {
			return "-"
		}
		return strings.ReplaceAll(t, "\n", " ")
	case bool:
		return yesNo(t)
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, Display(item))
		}
		if len(parts) == 0 {
			return "-"
		}
		return strings.Join(parts, ",")
	case map[string]any:
		var buf bytes.Buffer
		if err := encodeJSON(&buf, t); err != nil {
			return fmt.Sprint(t)
		}
		return buf.String()
	default:
		return fmt.Sprint(t)
	}
}

// DateOnly shows a timestamp's date, as in 2026-10-12.
func DateOnly(v any) string {
	s := Display(v)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return s
}

// FieldOf shows one key of an object value, e.g. a creator's email.
func FieldOf(key string) func(any) string {
	return func(v any) string {
		var obj map[string]any
		if raw, ok := v.(json.RawMessage); ok && json.Unmarshal(raw, &obj) == nil {
			return Display(obj[key])
		}
		return Display(v)
	}
}

// APIUserDomain is the email domain of the user every API key acts as: the
// platform makes one per key, named after the key.
const APIUserDomain = "@api-user.chainstack.com"

// CreatorText shows who created a resource, from its creator object: an API
// key's user as the key's name, as the console lists it, and a person as
// their email.
func CreatorText(v any) string {
	var c struct {
		Email     string `json:"email"`
		FirstName string `json:"first_name"`
	}
	raw, ok := v.(json.RawMessage)
	if !ok || json.Unmarshal(raw, &c) != nil || c.Email == "" {
		return Display(v)
	}
	if name := strings.TrimSpace(c.FirstName); name != "" && strings.HasSuffix(strings.ToLower(c.Email), APIUserDomain) {
		return fmt.Sprintf("API key %q", name)
	}
	return c.Email
}

// RowsFor shows every field of one resource, in its order, as table rows:
// with the column's label and format when the resource has a column for it.
func RowsFor(obj *Object, columns []Column) []Row {
	rows := make([]Row, 0, len(obj.keys))
	for _, key := range obj.keys {
		col := columnFor(key, columns)
		rows = append(rows, Row{Field: key, Label: col.Label, Value: cell(col, obj), Hidden: col.Hidden})
	}
	return rows
}

// List prints a list. JSON and YAML get {"schema", "items", "has_more"};
// a table or markdown gets the rows, with a stderr note when the limit left
// rows out. --fields trims each item and, for a table, picks the columns.
// noun names the rows in notes, e.g. "projects".
func (p *Printer) List(items []*Object, hasMore bool, columns []Column, wide bool, noun string) error {
	p.ProgressDone()
	shown := make([]Column, 0, len(columns))
	for _, col := range columns {
		if (wide || !col.Wide) && !col.Hidden {
			shown = append(shown, col)
		}
	}
	if len(p.Fields) > 0 {
		trimmed, err := selectItemFields(items, p.Fields)
		if err != nil {
			return err
		}
		items = trimmed
		shown = shown[:0]
		for _, field := range p.Fields {
			shown = append(shown, columnFor(field, columns))
		}
	}
	switch p.Format {
	case FormatJSON:
		return p.writeJSON(p.Out, listEnvelope(items, hasMore), p.Indent)
	case FormatYAML:
		return p.writeYAML(listEnvelope(items, hasMore))
	}
	if len(items) == 0 {
		p.console.Info("No %s found.", noun)
		return nil
	}
	text := tableList(items, shown)
	if p.Format == FormatMarkdown {
		text = markdownList(items, shown)
	}
	if err := writeOut(p.Out, text); err != nil {
		return err
	}
	if hasMore {
		p.console.Info("More %s exist; drop --limit to see them all.", noun)
	}
	return nil
}

func listEnvelope(items []*Object, hasMore bool) *Object {
	if items == nil {
		items = []*Object{}
	}
	return NewObject().Set("schema", Schema).Set("items", items).Set("has_more", hasMore)
}

// selectItemFields keeps only the given fields in each item, in the order
// given; an item without one gets null. A field no item has is an error that
// lists the ones they do — unless the list is empty, with nothing to check.
func selectItemFields(items []*Object, fields []string) ([]*Object, error) {
	var available []string
	seen := map[string]bool{}
	for _, item := range items {
		for _, key := range item.keys {
			if !seen[key] {
				seen[key] = true
				available = append(available, key)
			}
		}
	}
	if len(items) > 0 {
		for _, field := range fields {
			if !seen[field] {
				return nil, Invalid(fmt.Sprintf("unknown field %q in --fields", field),
					"Available fields: "+strings.Join(available, ", ")+".")
			}
		}
	}
	selected := make([]*Object, 0, len(items))
	for _, item := range items {
		obj := NewObject()
		for _, field := range fields {
			obj.Set(field, item.values[field])
		}
		selected = append(selected, obj)
	}
	return selected, nil
}

// columnFor is the resource's column for a field, or a plain one labelled
// after the field.
func columnFor(field string, columns []Column) Column {
	for _, col := range columns {
		if col.Field == field {
			return col
		}
	}
	return Column{Field: field, Label: strings.ToUpper(strings.ReplaceAll(field, "_", " "))}
}

func cell(col Column, obj *Object) string {
	value, ok := obj.Get(col.Field)
	switch {
	case !ok:
		return "-"
	case col.Format != nil:
		return col.Format(value)
	default:
		return Display(value)
	}
}

// tableList aligns a list in columns under their labels, with no trailing
// spaces.
func tableList(items []*Object, columns []Column) string {
	lines := make([][]string, 0, len(items)+1)
	header := make([]string, 0, len(columns))
	for _, col := range columns {
		header = append(header, terminalSafe(col.Label))
	}
	lines = append(lines, header)
	for _, item := range items {
		line := make([]string, 0, len(columns))
		for _, col := range columns {
			line = append(line, terminalSafe(cell(col, item)))
		}
		lines = append(lines, line)
	}
	widths := make([]int, len(columns))
	for _, line := range lines {
		for i, c := range line {
			widths[i] = max(widths[i], utf8.RuneCountInString(c))
		}
	}
	var sb strings.Builder
	for _, line := range lines {
		for i, c := range line {
			sb.WriteString(c)
			if i < len(line)-1 {
				sb.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c)+2))
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

// markdownList is a markdown table with a header of field names, so an agent
// reading it sees the same names as in JSON and --fields.
func markdownList(items []*Object, columns []Column) string {
	var sb strings.Builder
	sb.WriteString("|")
	for _, col := range columns {
		sb.WriteString(" " + markdownCell(col.Field) + " |")
	}
	sb.WriteString("\n|")
	sb.WriteString(strings.Repeat("---|", len(columns)))
	sb.WriteString("\n")
	for _, item := range items {
		sb.WriteString("|")
		for _, col := range columns {
			sb.WriteString(" " + markdownCell(cell(col, item)) + " |")
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
