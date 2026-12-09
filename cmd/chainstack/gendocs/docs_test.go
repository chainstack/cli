package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

func TestEscapeMDX(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`each line is one {"warning"} object`, `each line is one \{"warning"\} object`},
		{"get <node-id> <rule-id>", `get \<node-id\> \<rule-id\>`},
		{"as in *.example.com, or * for any origin", `as in \*.example.com, or \* for any origin`},
		{"the `<node-id>` and `{x}` stay", "the `<node-id>` and `{x}` stay"},
		{"fields node_id and created_at, _not_ this", `fields node_id and created_at, \_not\_ this`},
		{"see https://docs.chainstack.com/docs/add-ons.", "see [https://docs.chainstack.com/docs/add-ons](https://docs.chainstack.com/docs/add-ons)."},
		{"a stray ` backtick and {x}", "a stray \\` backtick and \\{x\\}"},
		{"# not a heading\nnor $math$ or [link]", `\# not a heading` + "\n" + `nor \$math\$ or \[link\]`},
		{"a host name without https:// or a path", "a host name without https:// or a path"},
		{"issue #12 stays", "issue #12 stays"},
		{"see https://api.x.com/v2/nodes/{id}/ for it", `see [https://api.x.com/v2/nodes/\{id\}/](https://api.x.com/v2/nodes/%7Bid%7D/) for it`},
		{"(see https://en.wikipedia.org/wiki/A_(b)).", `(see [https://en.wikipedia.org/wiki/A\_(b)](https://en.wikipedia.org/wiki/A_%28b%29)).`},
		{"no ~~strike~~, &copy; or &#123; here, but Q&A stays", `no \~\~strike\~\~, \&copy; or \&#123; here, but Q&A stays`},
	} {
		assert.Equal(t, tc.want, escapeMDX(tc.in), tc.in)
	}
}

// testTree is a small command tree: a root with a persistent flag, a group with
// an alias, and a command with flags.
func testTree() *cobra.Command {
	root := &cobra.Command{Use: "tool", Short: "Do things", Long: "tool does {things}.", Example: "  tool group run"}
	root.PersistentFlags().StringP("output", "o", "", "a format (default: table)")
	group := &cobra.Command{
		Use: "group", Aliases: []string{"g"}, Short: "Group things", Long: "group groups.",
		Example: "  tool group run", Run: func(*cobra.Command, []string) {},
	}
	run := &cobra.Command{
		Use: "run <id>", Aliases: []string{"rm"}, Short: "Run a thing", Long: "run runs <id>.",
		Example: "  tool group run X-1\n  tool g rm X-1 --mode a", Run: func(*cobra.Command, []string) {},
	}
	run.Flags().String("mode", "", "a|b, the mode (default: a)")
	run.Flags().Bool("yes", false, "don't ask (default: ask)")
	run.Flags().Bool("legacy", false, "an old flag (default: off)")
	_ = run.Flags().MarkHidden("legacy")
	hidden := &cobra.Command{Use: "secret", Hidden: true, Run: func(*cobra.Command, []string) {}}
	group.AddCommand(run, hidden)
	root.AddCommand(group)
	return root
}

func TestPage(t *testing.T) {
	root := testTree()
	run, _, err := root.Find([]string{"group", "run"})
	require.NoError(t, err)

	assert.Equal(t, `---
title: "tool group run"
sidebarTitle: "group run"
description: "Run a thing"
---

run runs \<id\>.

## Usage

`+"```bash\ntool group run <id> [flags]\n```"+`

Aliases: `+"`rm`"+`.

## Examples

`+"```bash\ntool group run X-1\ntool g rm X-1 --mode a\n```"+`

## Flags

| Flag | Description |
| --- | --- |
| `+"`--mode string`"+` | a\|b, the mode (default: a) |
| `+"`--yes`"+` | don't ask (default: ask) |

## Global flags

`+"`-o, --output`"+` — described on [`+"`tool`"+`](/ref/tool).

## See also

- [`+"`tool group`"+`](/ref/tool-group): Group things
`, page(run, "ref", "v1.2.3"))

	group, _, err := root.Find([]string{"group"})
	require.NoError(t, err)
	got := page(group, "ref", "v1.2.3")
	assert.Contains(t, got, "```bash\ntool group <command>\n```", "a group takes a command")
	assert.Contains(t, got, "| [`tool group run`](/ref/tool-group-run) | Run a thing |")
	assert.NotContains(t, got, "secret", "hidden commands get no page and no row")

	got = page(root, "ref", "v1.2.3")
	assert.Contains(t, got, "tool does \\{things\\}.\n\nThis reference is generated from tool 1.2.3, the same text `--help` prints.")
	assert.Contains(t, got, "| `-o, --output string` | a format (default: table) |", "the root's own flags are its flags")
	assert.NotContains(t, got, "## See also")
	assert.NotContains(t, got, "## Global flags")
}

func TestParagraphs(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"a wrapped\nline, and\n- not a list\nhere\n\nnext {p}", "a wrapped line, and\n- not a list here\n\nnext \\{p\\}"},
		{"options:\n1. one\n2. two", "options:\n1. one\n2. two"},
		{"wrapped so that\n--- stays text", "wrapped so that --- stays text"},
		{"import the key first.\n\nexport it after.", "&#105;mport the key first.\n\n&#101;xport it after."},
		{"  indented\n  lines  \n", "indented lines"},
	} {
		assert.Equal(t, tc.want, paragraphs(tc.in), tc.in)
	}
	assert.Equal(t, `a b \| c`, cell("a b\n| c"), "a line break or pipe can't end the row")
}

func TestWriteDocs(t *testing.T) {
	dir := t.TempDir()
	// The last run's pages, listed in its nav.json, and pages it didn't write.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nav.json"),
		[]byte(`{"group":"tool","pages":["ref/tool",{"group":"tool gone","pages":["ref/tool-gone"]}]}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tool-gone.mdx"), []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tool-notes.mdx"), []byte("hand-written"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "guide.mdx"), []byte("hand-written"), 0o600))

	n, err := writeDocs(testTree(), dir, "ref", "v1.2.3")

	require.NoError(t, err)
	assert.Equal(t, 3, n)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"guide.mdx", "nav.json", "tool-group-run.mdx", "tool-group.mdx", "tool-notes.mdx", "tool.mdx"}, names,
		"a gone command's page is removed; pages the last run didn't write stay")

	nav, err := os.ReadFile(filepath.Join(dir, "nav.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"group":"tool","pages":["ref/tool",{"group":"tool group","pages":["ref/tool-group","ref/tool-group-run"]}]}`, string(nav))

	n, err = writeDocs(testTree(), dir, "ref", "v1.2.3")
	require.NoError(t, err, "a second run replaces the first's pages")
	assert.Equal(t, 3, n)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "nav.json"), []byte("not json"), 0o600))
	_, err = writeDocs(testTree(), dir, "ref", "v1.2.3")
	assert.ErrorContains(t, err, "nav.json", "an unreadable nav.json stops the run rather than leave pages behind")
}

// unescaped finds MDX that would break the build or render as markup: outside
// code blocks and code spans, a <, {, } or * with no backslash before it.
var unescaped = regexp.MustCompile(`(^|[^\\])[<{}*]`)

func TestTheCLIsPages(t *testing.T) {
	root := cli.NewRootCmd(cli.IO{Getenv: func(string) string { return "" }})
	dir := t.TempDir()

	n, err := writeDocs(root, dir, "reference/cli", "v0.1.0")

	require.NoError(t, err)
	cmds := commands(root)
	assert.Equal(t, len(cmds), n)
	navJSON, err := os.ReadFile(filepath.Join(dir, "nav.json"))
	require.NoError(t, err)
	var nav any
	require.NoError(t, json.Unmarshal(navJSON, &nav))
	listed := navPages(nav)
	for _, cmd := range cmds {
		path := cmd.CommandPath()
		assert.Contains(t, listed, "reference/cli/"+slug(cmd), "%s is in the navigation", path)
		body, err := os.ReadFile(filepath.Join(dir, slug(cmd)+".mdx"))
		require.NoError(t, err, path)
		text := string(body)
		assert.True(t, strings.HasPrefix(text, "---\ntitle: \""+path+"\"\n"), path)
		assert.NotRegexp(t, `\]\(https?://\)`, text, "%s links a URL with no host", path)
		for i, line := range strings.Split(prose(text), "\n") {
			assert.False(t, unescaped.MatchString(line), "%s, prose line %d: %q", path, i+1, line)
		}
	}
	assert.Len(t, listed, len(cmds), "each page once")
	assert.True(t, slices.ContainsFunc(cmds, func(c *cobra.Command) bool { return c.CommandPath() == "chainstack access-rules set-status" }))
}

var codeSpan = regexp.MustCompile("`[^`]*`")

// prose is a page without its frontmatter, code blocks and code spans.
func prose(page string) string {
	_, body, _ := strings.Cut(strings.TrimPrefix(page, "---\n"), "\n---\n")
	var out []string
	inCode := false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if !inCode {
			out = append(out, codeSpan.ReplaceAllString(line, ""))
		}
	}
	return strings.Join(out, "\n")
}

func TestReleaseNote(t *testing.T) {
	assert.Empty(t, releaseNote("v0.1.0"))
	for _, v := range []string{"08f4272-dirty", "v0.1.0-3-g1234567", "dev"} {
		assert.Contains(t, releaseNote(v), "isn't a release version", v)
	}
}
