package chainstack_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
)

func objects(t *testing.T, raws ...string) []*chainstack.Object {
	t.Helper()
	msgs := make([]json.RawMessage, 0, len(raws))
	for _, raw := range raws {
		msgs = append(msgs, json.RawMessage(raw))
	}
	objs, err := chainstack.ObjectsFromJSON(msgs)
	require.NoError(t, err)
	return objs
}

var testColumns = []chainstack.Column{
	{Field: "id", Label: "ID"},
	{Field: "name", Label: "NAME"},
	{Field: "created_at", Label: "CREATED", Format: chainstack.DateOnly},
	{Field: "creator", Label: "CREATOR", Format: chainstack.FieldOf("email"), Wide: true},
}

func twoProjects(t *testing.T) []*chainstack.Object {
	t.Helper()
	return objects(t,
		`{"id":"PR-1","name":"Prod — EU","created_at":"2026-10-01T09:30:00.123Z","creator":{"email":"a@example.com","id":"UR-1"},"big":12345678901234567890}`,
		`{"id":"PR-22","name":"b","created_at":"2026-10-02T09:30:00Z","creator":{"email":"b@example.com"},"members":3}`)
}

func TestObjectFromJSON_KeepsTheAPIsOrderAndValues(t *testing.T) {
	obj := objects(t, `{"z":1,"a":{"y":2,"b":3},"n":12345678901234567890,"u":"https://x/?a=1&b=2"}`)[0]

	assert.Equal(t, []string{"z", "a", "n", "u"}, obj.Keys())
	p, out, _ := printTo(chainstack.FormatJSON)
	require.NoError(t, p.Resource(obj, nil))
	got := out.String()
	assert.JSONEq(t, `{"schema":"chainstack/v0","z":1,"a":{"y":2,"b":3},"n":12345678901234567890,"u":"https://x/?a=1&b=2"}`, got)
	assertInOrder(t, got, `"schema"`, `"z"`, `"a"`, `"y"`, `"b"`, `"n"`, `"u"`)
	assert.Contains(t, got, "12345678901234567890", "numbers aren't rounded")
	assert.Contains(t, got, "a=1&b=2", "'&' isn't escaped")
}

func TestObjectFromJSON_RejectsWhatIsntAnObject(t *testing.T) {
	for _, raw := range []string{`[1,2]`, `"text"`, `{"a":`, ``} {
		_, err := chainstack.ObjectFromJSON(json.RawMessage(raw))
		e := chainstack.AsError(err)
		assert.Equal(t, chainstack.CodeServerError, e.Code, raw)
		assert.Equal(t, chainstack.ExitTransient, e.Exit, raw)
	}
}

func TestDisplay(t *testing.T) {
	cases := map[string]string{
		`null`:                   "-",
		`""`:                     "-",
		`"two\nlines"`:           "two lines",
		`true`:                   "yes",
		`12345678901234567890`:   "12345678901234567890",
		`["full","archive"]`:     "full,archive",
		`[]`:                     "-",
		`{"b":1,"a":"x"}`:        `{"a":"x","b":1}`,
		`"2026-10-01T09:30:00Z"`: "2026-10-01T09:30:00Z",
	}
	for raw, want := range cases {
		assert.Equal(t, want, chainstack.Display(json.RawMessage(raw)), raw)
	}
	assert.Equal(t, "-", chainstack.Display(nil))
	assert.Equal(t, "2026-10-01", chainstack.DateOnly(json.RawMessage(`"2026-10-01T09:30:00Z"`)))
	assert.Equal(t, "soon", chainstack.DateOnly(json.RawMessage(`"soon"`)))
	assert.Equal(t, "a@example.com", chainstack.FieldOf("email")(json.RawMessage(`{"email":"a@example.com"}`)))
}

func TestCreatorText(t *testing.T) {
	for raw, want := range map[string]string{
		`{"email":"ak-1@api-user.chainstack.com","first_name":"Platform API key 23-11-2026"}`: `API key "Platform API key 23-11-2026"`,
		`{"email":"AK-1@API-USER.chainstack.com","first_name":"ci"}`:                          `API key "ci"`,
		`{"email":"ak-1@api-user.chainstack.com","first_name":""}`:                            "API key",
		`{"email":"dev@example.com","first_name":"Dev"}`:                                      "console",
		`{"id":"UR-1"}`: "unknown",
		`null`:          "-",
	} {
		assert.Equal(t, want, chainstack.CreatorText(json.RawMessage(raw)), raw)
	}
}

func TestPrinterList_JSONEnvelope(t *testing.T) {
	p, out, errOut := printTo(chainstack.FormatJSON)

	require.NoError(t, p.List(twoProjects(t), true, testColumns, false, "projects"))

	got := out.String()
	assert.JSONEq(t, `{"schema":"chainstack/v0","items":[`+
		`{"id":"PR-1","name":"Prod — EU","created_at":"2026-10-01T09:30:00.123Z","creator":{"email":"a@example.com","id":"UR-1"},"big":12345678901234567890},`+
		`{"id":"PR-22","name":"b","created_at":"2026-10-02T09:30:00Z","creator":{"email":"b@example.com"},"members":3}`+
		`],"has_more":true}`, got)
	assert.Equal(t, 1, strings.Count(got, "\n"), "one line for a pipe")
	assertInOrder(t, got, `"schema"`, `"items"`, `"id":"PR-1"`, `"name"`, `"created_at"`, `"creator"`, `"email"`, `"big"`,
		`"id":"PR-22"`, `"members"`, `"has_more"`)
	assert.Contains(t, got, "12345678901234567890")
	assert.Empty(t, errOut.String(), "has_more says it all in JSON")
}

func TestPrinterList_EmptyIsAnEmptyArray(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatJSON)
	require.NoError(t, p.List(nil, false, testColumns, false, "projects"))
	assert.JSONEq(t, `{"schema":"chainstack/v0","items":[],"has_more":false}`, out.String())

	p, out, _ = printTo(chainstack.FormatYAML)
	require.NoError(t, p.List(nil, false, testColumns, false, "projects"))
	assert.Equal(t, "schema: chainstack/v0\nitems: []\nhas_more: false\n", out.String())
}

func TestPrinterList_YAMLKeepsOrder(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatYAML, "name", "id")

	require.NoError(t, p.List(twoProjects(t), false, testColumns, false, "projects"))

	assert.Equal(t, "schema: chainstack/v0\nitems:\n- name: Prod — EU\n  id: PR-1\n- name: b\n  id: PR-22\nhas_more: false\n", out.String())
}

func TestPrinterList_Table(t *testing.T) {
	p, out, errOut := printTo(chainstack.FormatTable)
	require.NoError(t, p.List(twoProjects(t), false, testColumns, false, "projects"))
	assert.Equal(t, ""+
		"ID     NAME       CREATED\n"+
		"PR-1   Prod — EU  2026-10-01\n"+
		"PR-22  b          2026-10-02\n", out.String(), "aligned by characters, not bytes; no trailing spaces")
	assert.Empty(t, errOut.String())

	p, out, _ = printTo(chainstack.FormatTable)
	require.NoError(t, p.List(twoProjects(t), false, testColumns, true, "projects"))
	assert.Contains(t, out.String(), "CREATOR\n")
	assert.Contains(t, out.String(), "a@example.com\n", "--wide adds the wide columns, formatted")
}

func TestPrinterList_TableNotes(t *testing.T) {
	p, out, errOut := printTo(chainstack.FormatTable)
	require.NoError(t, p.List(twoProjects(t), true, testColumns, false, "projects"))
	assert.NotEmpty(t, out.String())
	assert.Contains(t, errOut.String(), "More projects exist; drop --limit to see them all.")

	p, out, errOut = printTo(chainstack.FormatMarkdown)
	require.NoError(t, p.List(nil, false, testColumns, false, "access rules"))
	assert.Empty(t, out.String())
	assert.Contains(t, errOut.String(), "No access rules found.")
}

func TestPrinterList_Markdown(t *testing.T) {
	items := objects(t, `{"id":"PR-1","name":"a|b"}`)
	p, out, _ := printTo(chainstack.FormatMarkdown)

	require.NoError(t, p.List(items, false, testColumns, false, "projects"))

	assert.Equal(t, "| id | name | created_at |\n|---|---|---|\n| PR-1 | a\\|b | - |\n", out.String(),
		"headers are field names; a missing field is -")
}

func TestPrinterList_Fields(t *testing.T) {
	t.Run("trims every item, in the order given, null where an item lacks one", func(t *testing.T) {
		p, out, _ := printTo(chainstack.FormatJSON, "members", "id")
		require.NoError(t, p.List(twoProjects(t), false, testColumns, false, "projects"))
		got := out.String()
		assert.JSONEq(t, `{"schema":"chainstack/v0","items":[{"members":null,"id":"PR-1"},{"members":3,"id":"PR-22"}],"has_more":false}`, got)
		assertInOrder(t, got, `"members":null`, `"id":"PR-1"`, `"members":3`, `"id":"PR-22"`)
	})

	t.Run("picks the table's columns, with the resource's labels and formats", func(t *testing.T) {
		p, out, _ := printTo(chainstack.FormatTable, "creator", "members")
		require.NoError(t, p.List(twoProjects(t), false, testColumns, false, "projects"))
		assert.Equal(t, "CREATOR        MEMBERS\na@example.com  -\nb@example.com  3\n", out.String())
	})

	t.Run("a field no item has is the caller's to fix", func(t *testing.T) {
		p, out, _ := printTo(chainstack.FormatJSON, "nope")
		err := p.List(twoProjects(t), false, testColumns, false, "projects")
		e := chainstack.AsError(err)
		assert.Equal(t, chainstack.CodeInvalid, e.Code)
		assert.Equal(t, "Available fields: id, name, created_at, creator, big, members.", e.Hint)
		assert.Empty(t, out.String())
	})

	t.Run("an empty list has nothing to check", func(t *testing.T) {
		p, out, _ := printTo(chainstack.FormatJSON, "nope")
		require.NoError(t, p.List(nil, false, testColumns, false, "projects"))
		assert.JSONEq(t, `{"schema":"chainstack/v0","items":[],"has_more":false}`, out.String())
	})
}

func TestRowsFor_ShowsEveryField(t *testing.T) {
	obj := objects(t, `{"id":"PR-1","created_at":"2026-10-01T09:30:00Z","node_id":"ND-1","creator":{"email":"a@example.com"}}`)[0]

	rows := chainstack.RowsFor(obj, testColumns)

	assert.Equal(t, []chainstack.Row{
		{Field: "id", Label: "ID", Value: "PR-1"},
		{Field: "created_at", Label: "CREATED", Value: "2026-10-01"},
		{Field: "node_id", Label: "NODE ID", Value: "ND-1"},
		{Field: "creator", Label: "CREATOR", Value: "a@example.com"},
	}, rows)
}

// hostile is what an org member could put in a project name: clear the
// screen, set the window title, ring the bell, return to the line's start and
// overwrite it, plus a C1 control and a right-to-left override.
const hostile = "prod\x1b[2J\x1b]0;pwned\a\rFAKE\tx\u009b\u202eevil"

// assertTerminalSafe checks s for anything a terminal may act on: invalid
// UTF-8, C0 controls other than line ends, DEL, C1 controls, bidirectional
// controls, and line and paragraph separators. The list is written out here
// rather than taken from the code under test.
func assertTerminalSafe(t *testing.T, s string) {
	t.Helper()
	assert.True(t, utf8.ValidString(s), "invalid UTF-8 reaches the terminal in %q", s)
	for _, r := range s {
		unsafe := (r < 0x20 && r != '\n') || (r >= 0x7F && r <= 0x9F) ||
			r == 0x061C || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) ||
			(r >= 0x2066 && r <= 0x2069) || r == 0x2028 || r == 0x2029
		assert.False(t, unsafe, "%U reaches the terminal in %q", r, s)
	}
}

func TestTerminalOutputEscapesControlCharacters(t *testing.T) {
	name, err := json.Marshal(hostile)
	require.NoError(t, err)
	item := objects(t, `{"id":"PR-1","name":`+string(name)+`,"created_at":"2026-10-01T09:30:00Z"}`)[0]
	wants := map[chainstack.Format]string{
		chainstack.FormatTable: `prod\x1b[2J\x1b]0;pwned\x07 FAKE x\x9b\u202eevil`,
		// markdown escapes the backslashes and brackets, so it renders as the table shows it
		chainstack.FormatMarkdown: `prod\\x1b\[2J\\x1b\]0;pwned\\x07 FAKE x\\x9b\\u202eevil`,
	}

	for _, format := range []chainstack.Format{chainstack.FormatTable, chainstack.FormatMarkdown} {
		want := wants[format]
		p, out, _ := printTo(format)
		require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))
		assertTerminalSafe(t, out.String())
		assert.Contains(t, out.String(), want, "%s: escaped, still visible", format)

		p, out, _ = printTo(format)
		require.NoError(t, p.Resource(item, chainstack.RowsFor(item, testColumns)))
		assertTerminalSafe(t, out.String())
		assert.Contains(t, out.String(), want, "%s: a get's rows too", format)
	}

	p, out, _ := printTo(chainstack.FormatTable)
	require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, 2, "a carriage return or tab can't break the row")
	assert.Equal(t, strings.Index(lines[0], "CREATED"), strings.Index(lines[1], "2026-10-01"), "columns still line up")

	p, out, _ = printTo(chainstack.FormatJSON)
	require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))
	assert.Contains(t, out.String(), `\u001b[2J`, "JSON keeps the value, escaped by the encoder")
}

func TestTextErrorsAndWarningsEscapeControlCharacters(t *testing.T) {
	p, _, errOut := printTo(chainstack.FormatTable)
	p.Verbose = true
	p.Error(&chainstack.Error{
		Code: "invalid", Message: hostile, Hint: hostile, Detail: hostile,
		Fields: map[string][]string{"name\x1b": {hostile}},
	})
	p.Warning("%s", hostile)

	assertTerminalSafe(t, errOut.String())
	assert.Contains(t, errOut.String(), `prod\x1b[2J`)
}

func TestTerminalOutputLeavesOrdinaryTextAlone(t *testing.T) {
	item := objects(t, `{"id":"PR-1","name":"Prod — EU 👩‍💻 Zürich","created_at":"2026-10-01T09:30:00Z"}`)[0]
	p, out, _ := printTo(chainstack.FormatTable)

	require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))

	assert.Contains(t, out.String(), "Prod — EU 👩‍💻 Zürich")
}

// sly is what JSON allows raw but a terminal may act on: C1 (OSC to set the
// title, ST, CSI to clear the screen), DEL, bidirectional controls and marks,
// and a line separator.
const sly = "a\u009d0;pwned\u009cb\u009b2Jc\u007fd\u202eE\u2066F\u061cG\u200eH\u2028I"

func TestJSONOutputEscapesWhatTerminalsActOn(t *testing.T) {
	name, err := json.Marshal(sly)
	require.NoError(t, err)
	item := objects(t, `{"id":"PR-1","name":`+string(name)+`}`)[0]

	for _, indent := range []bool{false, true} {
		p, out, _ := printTo(chainstack.FormatJSON)
		p.Indent = indent
		require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))

		assertTerminalSafe(t, out.String())
		var got struct {
			Items []struct{ Name string } `json:"items"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, sly, got.Items[0].Name, "a program reading the JSON gets the API's exact value")
	}

	p, _, errOut := printTo(chainstack.FormatJSON)
	p.Error(&chainstack.Error{Code: "invalid", Message: sly})
	assertTerminalSafe(t, errOut.String())
}

func TestJSONOutputReplacesInvalidUTF8(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatJSON)

	require.NoError(t, p.Resource(chainstack.NewObject().Set("raw", json.RawMessage("\"a\x9bz\"")), nil))

	assertTerminalSafe(t, out.String())
	assert.Contains(t, out.String(), `a\ufffdz`)
}

func TestYAMLOutputEscapesControlCharacters(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatYAML)

	require.NoError(t, p.Resource(chainstack.NewObject().Set("name", "a\u009b2Jb\u007fc"), nil))

	assert.NotContains(t, out.String(), "\u009b")
	assert.NotContains(t, out.String(), "\u007f")
}

func TestTerminalOutputCoversInvalidUTF8AndDirectionalMarks(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatTable)

	require.NoError(t, p.Resource(chainstack.NewObject(), []chainstack.Row{
		{Field: "a", Label: "BYTE\x9b", Value: "z\xc2"},
		{Field: "b", Label: "MARKS", Value: "\u061c123-456\u200e\u200f"},
	}))

	assertTerminalSafe(t, out.String())
	assert.Contains(t, out.String(), `\u061c123-456\u200e\u200f`)
}

func TestMarkdownEscapesBackslashesBeforePipes(t *testing.T) {
	items := objects(t, `{"id":"PR-1","name":"safe\\|consortium"}`)
	p, out, _ := printTo(chainstack.FormatMarkdown)

	require.NoError(t, p.List(items, false, testColumns, false, "projects"))

	assert.Contains(t, out.String(), `| safe\\\|consortium |`, "the pipe stays inside the cell")
}

func TestTerminalOutputSeparatorsAloneBecomeSpaces(t *testing.T) {
	// A line or paragraph separator as the only odd character still can't
	// start a new line inside a row.
	item := objects(t, `{"id":"PR-1","name":"a\u2028b\u2029c"}`)[0]

	for _, format := range []chainstack.Format{chainstack.FormatTable, chainstack.FormatMarkdown} {
		p, out, _ := printTo(format)
		require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))
		assertTerminalSafe(t, out.String())
		assert.Contains(t, out.String(), "a b c", format)

		p, out, _ = printTo(format)
		require.NoError(t, p.Resource(item, chainstack.RowsFor(item, testColumns)))
		assertTerminalSafe(t, out.String())
		assert.Contains(t, out.String(), "a b c", format)
	}
}

func TestMarkdown_NamesStayText(t *testing.T) {
	name, err := json.Marshal("![x](https://example.com/a.png) [click](https://example.com) <img src=x> **bold** `code` ~~gone~~ eth_node_cli_test")
	require.NoError(t, err)
	item := objects(t, `{"id":"PR-1","name":`+string(name)+`,"created_at":"2026-10-01T09:30:00Z"}`)[0]
	want := `!\[x\](https://example.com/a.png) \[click\](https://example.com) \<img src=x\> ` +
		"\\*\\*bold\\*\\* \\`code\\` \\~\\~gone\\~\\~ eth_node_cli_test"

	p, out, _ := printTo(chainstack.FormatMarkdown)
	require.NoError(t, p.List([]*chainstack.Object{item}, false, testColumns, false, "projects"))
	assert.Contains(t, out.String(), want, "a list's cell")
	assert.Contains(t, out.String(), "| id | name | created_at |", "field names aren't escaped")

	p, out, _ = printTo(chainstack.FormatMarkdown)
	require.NoError(t, p.Resource(item, chainstack.RowsFor(item, testColumns)))
	assert.Contains(t, out.String(), "| name | "+want+" |", "a get's row")
	assert.NotRegexp(t, `(^|[^\\])\]\(|!\[|(^|[^\\])<img`, out.String(), "no link, image or tag left unescaped")

	// A character reference stays text: rendered, &#x202E; would be the
	// right-to-left override that terminalSafe escapes when it's raw.
	for _, ref := range []string{"&#x202E;", "&#8238;", "&rlo;", "&lt;img&gt;"} {
		name, err := json.Marshal("a" + ref + "b")
		require.NoError(t, err)
		obj := objects(t, `{"id":"PR-3","name":`+string(name)+`,"created_at":"2026-10-01T09:30:00Z"}`)[0]
		p, out, _ = printTo(chainstack.FormatMarkdown)
		require.NoError(t, p.Resource(obj, chainstack.RowsFor(obj, testColumns)))
		assert.Contains(t, out.String(), "| name | a"+strings.ReplaceAll(ref, "&", `\&`)+"b |", ref)
	}

	p, out, _ = printTo(chainstack.FormatMarkdown)
	plain := objects(t, `{"id":"PR-2","name":"Prod (EU) — v2.1!","created_at":"2026-10-01T09:30:00Z"}`)[0]
	require.NoError(t, p.Resource(plain, chainstack.RowsFor(plain, testColumns)))
	assert.Contains(t, out.String(), "| name | Prod (EU) — v2.1! |", "nothing to escape")
}
