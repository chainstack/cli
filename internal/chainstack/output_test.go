package chainstack_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

func TestResolveFormat(t *testing.T) {
	cases := []struct {
		name    string
		flag    string
		env     string
		tty     bool
		want    chainstack.Format
		wantErr bool
	}{
		{"terminal default", "", "", true, chainstack.FormatTable, false},
		{"pipe default", "", "", false, chainstack.FormatJSON, false},
		{"env beats the default", "", "markdown", true, chainstack.FormatMarkdown, false},
		{"flag beats env", "yaml", "markdown", false, chainstack.FormatYAML, false},
		{"case and spaces", " JSON ", "", true, chainstack.FormatJSON, false},
		{"unknown flag falls back", "xml", "", true, chainstack.FormatTable, true},
		{"unknown env falls back", "", "xml", false, chainstack.FormatJSON, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := chainstack.ResolveFormat(tc.flag, tc.env, tc.tty)
			assert.Equal(t, tc.want, got)
			if tc.wantErr {
				var e *chainstack.Error
				require.ErrorAs(t, err, &e)
				assert.Equal(t, chainstack.ExitInvalid, e.Exit)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func sample() (*chainstack.Object, []chainstack.Row) {
	obj := chainstack.NewObject().
		Set("name", "my-node").
		Set("url", "https://example.com/?a=1&b=2").
		Set("nested", json.RawMessage(`{"z":1,"a":2}`))
	rows := []chainstack.Row{
		{Field: "name", Label: "NAME", Value: "my-node"},
		{Field: "url", Label: "URL", Value: "https://example.com/?a=1&b=2"},
		{Field: "nested", Label: "NESTED", Value: "z=1 | a=2"},
	}
	return obj, rows
}

func printTo(format chainstack.Format, fields ...string) (p *chainstack.Printer, out, errOut *bytes.Buffer) {
	out, errOut = &bytes.Buffer{}, &bytes.Buffer{}
	p = chainstack.NewPrinter(out, errOut, format, false)
	p.Fields = fields
	return p, out, errOut
}

func TestPrinterResource_JSON(t *testing.T) {
	// Given a resource printed as JSON for a pipe
	p, out, _ := printTo(chainstack.FormatJSON)
	obj, rows := sample()

	// When it's printed
	require.NoError(t, p.Resource(obj, rows))

	// Then it's one line, schema first, keys in order, '&' unescaped
	got := out.String()
	assert.JSONEq(t, `{"schema":"chainstack/v1","name":"my-node","url":"https://example.com/?a=1&b=2","nested":{"z":1,"a":2}}`, got)
	assert.Equal(t, 1, strings.Count(got, "\n"))
	assertInOrder(t, got, `"schema"`, `"name"`, `"url"`, `"nested"`, `"z"`, `"a"`)
	assert.Contains(t, got, "a=1&b=2")
}

// assertInOrder checks that each part appears after the one before it.
func assertInOrder(t *testing.T, s string, parts ...string) {
	t.Helper()
	last := -1
	for _, part := range parts {
		i := strings.Index(s, part)
		assert.Greater(t, i, last, "%s out of order in %s", part, s)
		last = i
	}
}

func TestPrinterResource_SchemaIsTheCLIs(t *testing.T) {
	for _, format := range []chainstack.Format{chainstack.FormatJSON, chainstack.FormatYAML} {
		// Given a resource whose API object has a top-level schema field of its own
		p, out, _ := printTo(format)
		obj := chainstack.NewObject().Set("name", "my-node").Set("schema", "api/v9")

		// When it's printed
		require.NoError(t, p.Resource(obj, nil))

		// Then the label is the CLI's, once, and the API's value is left out
		got := out.String()
		assert.Contains(t, got, chainstack.Schema, format)
		assert.NotContains(t, got, "api/v9", format)
		assert.Equal(t, 1, strings.Count(got, "schema"), format)
	}
}

func TestPrinterResource_JSONIndentedInATerminal(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatJSON)
	p.Indent = true
	obj, rows := sample()

	require.NoError(t, p.Resource(obj, rows))

	assert.Contains(t, out.String(), "{\n  \"schema\": \"chainstack/v1\",\n  \"name\": \"my-node\",")
}

func TestPrinterResource_YAMLKeepsOrder(t *testing.T) {
	p, out, _ := printTo(chainstack.FormatYAML)
	obj, rows := sample()

	require.NoError(t, p.Resource(obj, rows))

	assert.Equal(t, "schema: chainstack/v1\nname: my-node\nurl: https://example.com/?a=1&b=2\nnested:\n  z: 1\n  a: 2\n", out.String())
}

func TestPrinterResource_TableAndMarkdown(t *testing.T) {
	obj, rows := sample()

	table, tableOut, _ := printTo(chainstack.FormatTable)
	require.NoError(t, table.Resource(obj, rows))
	assert.Equal(t, "NAME    my-node\nURL     https://example.com/?a=1&b=2\nNESTED  z=1 | a=2\n", tableOut.String())

	markdown, markdownOut, _ := printTo(chainstack.FormatMarkdown)
	require.NoError(t, markdown.Resource(obj, rows))
	assert.Equal(t, "| Field | Value |\n|---|---|\n| name | my-node |\n| url | https://example.com/?a=1&b=2 |\n| nested | z=1 \\| a=2 |\n",
		markdownOut.String())
}

func TestPrinterResource_Fields(t *testing.T) {
	obj, rows := sample()

	// Given --fields in a chosen order
	p, out, _ := printTo(chainstack.FormatJSON, "url", "name")
	require.NoError(t, p.Resource(obj, rows))
	assert.JSONEq(t, `{"schema":"chainstack/v1","url":"https://example.com/?a=1&b=2","name":"my-node"}`, out.String())
	assertInOrder(t, out.String(), `"schema"`, `"url"`, `"name"`)

	tableP, tableOut, _ := printTo(chainstack.FormatTable, "url", "name")
	require.NoError(t, tableP.Resource(obj, rows))
	assert.Equal(t, "URL   https://example.com/?a=1&b=2\nNAME  my-node\n", tableOut.String())

	// Given a field the resource doesn't have
	bad, badOut, _ := printTo(chainstack.FormatJSON, "nope")
	err := bad.Resource(obj, rows)

	// Then nothing is printed and the error lists the available fields
	var e *chainstack.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, chainstack.ExitInvalid, e.Exit)
	assert.Contains(t, e.Hint, "name, url, nested")
	assert.Empty(t, badOut.String())
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("no space left on device")
}

func TestPrinterResource_WriteFailureExitsTwo(t *testing.T) {
	obj, rows := sample()
	for _, format := range []chainstack.Format{chainstack.FormatJSON, chainstack.FormatYAML, chainstack.FormatTable, chainstack.FormatMarkdown} {
		p := chainstack.NewPrinter(failingWriter{}, io.Discard, format, false)

		err := p.Resource(obj, rows)

		var e *chainstack.Error
		require.ErrorAs(t, err, &e, format)
		assert.Equal(t, chainstack.CodeWriteError, e.Code, format)
		assert.Equal(t, chainstack.ExitTransient, e.Exit, format)
	}
}

func TestPrinterError(t *testing.T) {
	e := &chainstack.Error{
		Code: "throttled", Status: 429, Message: "too many requests", Hint: "Wait 7 seconds.",
		RetryAfter: 7, Fields: map[string][]string{"name": {"too long"}}, Detail: "<html>", Exit: 2,
	}

	// JSON and YAML output get a JSON error
	for _, format := range []chainstack.Format{chainstack.FormatJSON, chainstack.FormatYAML} {
		p, out, errOut := printTo(format)
		p.Error(e)
		assert.Empty(t, out.String())
		assert.JSONEq(t, `{"error":{"code":"throttled","status":429,"message":"too many requests","hint":"Wait 7 seconds.","fields":{"name":["too long"]},"retry_after":7}}`,
			errOut.String())
	}

	// Table output gets text, and the raw body only with --verbose
	p, _, errOut := printTo(chainstack.FormatTable)
	p.Error(e)
	assert.Equal(t, "✗ too many requests\n  name: too long\n  Wait 7 seconds.\n", errOut.String())

	p, _, errOut = printTo(chainstack.FormatTable)
	p.Verbose = true
	p.Error(e)
	assert.Contains(t, errOut.String(), "Response body: <html>")
}

func TestPrinterRequest(t *testing.T) {
	log := cloudapi.RequestLog{Method: "GET", Path: "/v2/organization/", Status: 200, Duration: 1234 * time.Microsecond}
	unanswered := cloudapi.RequestLog{Method: "GET", Path: "/v2/organization/", Duration: time.Second}

	p, _, errOut := printTo(chainstack.FormatTable)
	p.Request(log)
	assert.Empty(t, errOut.String(), "nothing without --verbose")

	p.Verbose = true
	p.Request(log)
	p.Request(unanswered)
	assert.Equal(t, "GET /v2/organization/ → 200 (1ms)\nGET /v2/organization/ → no response (1s)\n", errOut.String())

	jsonP, _, jsonErr := printTo(chainstack.FormatJSON)
	jsonP.Verbose = true
	jsonP.Request(log)
	jsonP.Request(unanswered)
	lines := strings.Split(strings.TrimSuffix(jsonErr.String(), "\n"), "\n")
	require.Len(t, lines, 2)
	assert.JSONEq(t, `{"request":{"method":"GET","path":"/v2/organization/","status":200,"duration_ms":1}}`, lines[0])
	assert.JSONEq(t, `{"request":{"method":"GET","path":"/v2/organization/","status":null,"duration_ms":1000}}`, lines[1])
}

func TestPrinter_StderrIsJSONLinesWithJSONOrYAMLOutput(t *testing.T) {
	e := &chainstack.Error{Code: "server_error", Status: 502, Message: "non-JSON response (HTTP 502)", Detail: "<html>", Exit: 2}
	for _, format := range []chainstack.Format{chainstack.FormatJSON, chainstack.FormatYAML} {
		// Given JSON or YAML output, a terminal on stderr and --verbose
		p, _, errOut := printTo(format)
		p.Notices, p.Verbose = true, true

		// When every kind of stderr message is printed
		p.Success("stored")
		p.Warning("Sending the API key over plain HTTP to %s", "10.0.0.1:9")
		p.Request(cloudapi.RequestLog{Method: "GET", Path: "/v2/organization/"})
		p.Error(e)

		// Then each line is one JSON object, the error last, its body in "detail"
		lines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
		require.Len(t, lines, 3, "the success notice is left out")
		for _, line := range lines {
			assert.True(t, json.Valid([]byte(line)), "%s: %s", format, line)
		}
		assert.JSONEq(t, `{"warning":{"message":"Sending the API key over plain HTTP to 10.0.0.1:9"}}`, lines[0])
		assert.Contains(t, lines[1], `{"request":`)
		assert.JSONEq(t, `{"error":{"code":"server_error","status":502,"message":"non-JSON response (HTTP 502)","detail":"<html>"}}`, lines[2])
	}
}

func TestPrinter_SuccessIsTerminalSafe(t *testing.T) {
	p, _, errOut := printTo(chainstack.FormatTable)
	p.Notices = true

	p.Success("Created project %s.", "PR-1\x1b]0;owned\x07")

	assert.NotContains(t, errOut.String(), "\x1b]", "an id from the API can't set the window title")
	assert.Contains(t, errOut.String(), `PR-1\x1b]0;owned\x07`)
}

func TestPrinter_PromptIsTerminalSafe(t *testing.T) {
	p, out, errOut := printTo(chainstack.FormatJSON)

	require.NoError(t, p.Prompt("Delete project PR-1 (evil\x1b]0;owned\x07)? [y/N] "))

	assert.Equal(t, `Delete project PR-1 (evil\x1b]0;owned\x07)? [y/N] `, errOut.String(), "escaped, and with no line end")
	assert.Empty(t, out.String(), "never on stdout")
}

func TestPrinter_TextMessagesHaveMarkers(t *testing.T) {
	for _, color := range []bool{false, true} {
		var errOut bytes.Buffer
		p := chainstack.NewPrinter(io.Discard, &errOut, chainstack.FormatTable, color)
		p.Notices = true

		p.Success("Created %s.", "PR-1")
		p.Warning("Careful.")
		p.Error(&chainstack.Error{Code: chainstack.CodeInvalid, Message: "bad input"})
		require.NoError(t, p.List(nil, false, nil, false, "nodes"))

		want := "✓ Created PR-1.\n! Careful.\n✗ bad input\n→ No nodes found.\n"
		if color {
			want = "\033[32m✓\033[0m Created PR-1.\n\033[33m!\033[0m Careful.\n\033[31m✗\033[0m bad input\n\033[36m→\033[0m No nodes found.\n"
		}
		assert.Equal(t, want, errOut.String(), "color %v", color)
	}
}
