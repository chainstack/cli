package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// writeDocs writes a page per command and nav.json to dir, first removing the
// pages the last run listed in its nav.json, so a command that's gone loses
// its page and nothing else in dir is touched. It returns how many pages it
// wrote.
func writeDocs(root *cobra.Command, dir, base, version string) (int, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return 0, err
	}
	if err := removeLastRun(dir); err != nil {
		return 0, err
	}
	cmds := commands(root)
	for _, cmd := range cmds {
		if writeErr := os.WriteFile(filepath.Join(dir, slug(cmd)+".mdx"), []byte(page(cmd, base, version)), 0o600); writeErr != nil {
			return 0, writeErr
		}
	}
	nav, err := json.MarshalIndent(navOf(root, base), "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(dir, "nav.json"), append(nav, '\n'), 0o600); err != nil {
		return 0, err
	}
	return len(cmds), nil
}

func removeLastRun(dir string) error {
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "nav.json")))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var nav any
	if err := json.Unmarshal(data, &nav); err != nil {
		return fmt.Errorf("read the last run's nav.json: %w", err)
	}
	for _, page := range navPages(nav) {
		err := os.Remove(filepath.Join(dir, path.Base(page)+".mdx"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// navPages are the page paths in navigation entries, in order.
func navPages(nav any) []string {
	switch nav := nav.(type) {
	case string:
		return []string{nav}
	case map[string]any:
		return navPages(nav["pages"])
	case []any:
		var pages []string
		for _, entry := range nav {
			pages = append(pages, navPages(entry)...)
		}
		return pages
	}
	return nil
}

// commands are the commands that get a page — every one --help lists — in the
// order the navigation shows them.
func commands(root *cobra.Command) []*cobra.Command {
	subs := subcommands(root)
	all := make([]*cobra.Command, 0, 1+len(subs))
	all = append(all, root)
	for _, sub := range subs {
		all = append(all, commands(sub)...)
	}
	return all
}

func subcommands(cmd *cobra.Command) []*cobra.Command {
	subs := make([]*cobra.Command, 0, len(cmd.Commands()))
	for _, sub := range cmd.Commands() {
		if sub.IsAvailableCommand() {
			subs = append(subs, sub)
		}
	}
	return subs
}

// slug is a command's page name: its path, hyphenated, as in
// chainstack-nodes-create.
func slug(cmd *cobra.Command) string {
	return strings.ReplaceAll(cmd.CommandPath(), " ", "-")
}

func link(cmd *cobra.Command, base string) string {
	return fmt.Sprintf("[`%s`](/%s/%s)", cmd.CommandPath(), base, slug(cmd))
}

// navOf is the navigation entry for a command: its page, or, for a command with
// subcommands, a group of its page and theirs — the shape of a group in the
// docs site's docs.json.
func navOf(cmd *cobra.Command, base string) any {
	page := base + "/" + slug(cmd)
	subs := subcommands(cmd)
	if len(subs) == 0 {
		return page
	}
	pages := []any{page}
	for _, sub := range subs {
		pages = append(pages, navOf(sub, base))
	}
	return struct {
		Group string `json:"group"`
		Pages []any  `json:"pages"`
	}{cmd.CommandPath(), pages}
}

// page renders a command's page. Help text is prose and gets escaped for MDX;
// usage and examples go in code blocks as --help prints them.
func page(cmd *cobra.Command, base, version string) string {
	var b strings.Builder
	sidebar := cmd.CommandPath()
	if cmd.HasParent() {
		sidebar = strings.TrimPrefix(sidebar, cmd.Root().Name()+" ")
	}
	fmt.Fprintf(&b, "---\ntitle: %s\nsidebarTitle: %s\ndescription: %s\n---\n\n",
		quote(cmd.CommandPath()), quote(sidebar), quote(cmd.Short))
	b.WriteString(paragraphs(cmd.Long) + "\n\n")
	if !cmd.HasParent() && version != "" {
		fmt.Fprintf(&b, "This reference is generated from %s %s, the same text `--help` prints.\n\n",
			cmd.Name(), strings.TrimPrefix(version, "v"))
	}

	fmt.Fprintf(&b, "## Usage\n\n```bash\n%s\n```\n\n", usage(cmd))
	if len(cmd.Aliases) > 0 {
		aliases := make([]string, 0, len(cmd.Aliases))
		for _, alias := range cmd.Aliases {
			aliases = append(aliases, "`"+alias+"`")
		}
		fmt.Fprintf(&b, "Aliases: %s.\n\n", strings.Join(aliases, ", "))
	}
	if example := dedent(cmd.Example); example != "" {
		fmt.Fprintf(&b, "## Examples\n\n```bash\n%s\n```\n\n", example)
	}

	if subs := subcommands(cmd); len(subs) > 0 {
		b.WriteString("## Commands\n\n| Command | Description |\n| --- | --- |\n")
		for _, sub := range subs {
			fmt.Fprintf(&b, "| %s | %s |\n", cell(link(sub, base)), cell(escapeMDX(sub.Short)))
		}
		b.WriteString("\n")
	}
	if rows := flagRows(cmd.NonInheritedFlags()); rows != "" {
		b.WriteString("## Flags\n\n| Flag | Description |\n| --- | --- |\n" + rows + "\n")
	}
	if inherited := flagNames(cmd.InheritedFlags()); inherited != "" {
		fmt.Fprintf(&b, "## Global flags\n\n%s — described on %s.\n\n", inherited, link(cmd.Root(), base))
	}

	if cmd.HasParent() {
		fmt.Fprintf(&b, "## See also\n\n- %s: %s\n", link(cmd.Parent(), base), escapeMDX(cmd.Parent().Short))
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// usage is a command's usage line; a command with subcommands takes one.
func usage(cmd *cobra.Command) string {
	if cmd.HasAvailableSubCommands() {
		return cmd.CommandPath() + " <command>"
	}
	return cmd.UseLine()
}

// flagRows are a table's rows for the flags, as --help names them, with their
// usage text.
func flagRows(flags *pflag.FlagSet) string {
	var b strings.Builder
	flags.VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		name, usage := pflag.UnquoteUsage(f)
		fmt.Fprintf(&b, "| %s | %s |\n", cell("`"+strings.TrimSpace(flagName(f)+" "+name)+"`"), cell(escapeMDX(usage)))
	})
	return b.String()
}

func flagNames(flags *pflag.FlagSet) string {
	var names []string
	flags.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			names = append(names, "`"+flagName(f)+"`")
		}
	})
	return strings.Join(names, ", ")
}

func flagName(f *pflag.Flag) string {
	if f.Shorthand != "" {
		return "-" + f.Shorthand + ", --" + f.Name
	}
	return "--" + f.Name
}

// dedent removes the two-space indent cobra examples have.
func dedent(example string) string {
	lines := strings.Split(strings.TrimRight(example, " \n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimPrefix(line, "  ")
	}
	return strings.Join(lines, "\n")
}

// quote is a YAML double-quoted string: Go's escapes are YAML's.
func quote(s string) string {
	return strconv.Quote(s)
}

// cell makes text safe in a table cell: a pipe would end the cell, even inside
// a code span, and a line break the row.
func cell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "|", `\|`)
}

var (
	blankLine  = regexp.MustCompile(`\n\s*\n`)
	listItem   = regexp.MustCompile(`^([-*+]|\d+[.)])\s`)
	esmKeyword = regexp.MustCompile(`^(import|export)\s`)
)

// paragraphs renders help text as MDX paragraphs. The lines --help wraps are
// joined, as Markdown would render them anyway, so a wrapped line can't start
// a list, a heading or a rule by accident; a line that starts a list item
// keeps its break. A paragraph can't start with import or export, which MDX
// reads as code.
func paragraphs(text string) string {
	paras := blankLine.Split(strings.TrimSpace(text), -1)
	out := make([]string, 0, len(paras))
	for _, para := range paras {
		lines := strings.Split(para, "\n")
		joined := strings.TrimSpace(lines[0])
		for _, line := range lines[1:] {
			line = strings.TrimSpace(line)
			if listItem.MatchString(line) {
				joined += "\n" + line
			} else {
				joined += " " + line
			}
		}
		escaped := escapeMDX(joined)
		if esmKeyword.MatchString(escaped) {
			escaped = fmt.Sprintf("&#%d;%s", escaped[0], escaped[1:])
		}
		out = append(out, escaped)
	}
	return strings.Join(out, "\n\n")
}

var (
	urlPattern = regexp.MustCompile("https?://[^\\s<>\"'`]+")
	entity     = regexp.MustCompile(`^#?[0-9A-Za-z]+;`)
)

// escapeMDX makes help text safe to render as MDX prose. Code spans stay as
// they are; URLs become links; elsewhere the characters MDX or Markdown would
// read as markup — JSX's < and {, emphasis, math — are escaped, and only
// those, since the docs site also serves the source to agents.
func escapeMDX(text string) string {
	var b strings.Builder
	for text != "" {
		start := strings.IndexByte(text, '`')
		if start < 0 {
			b.WriteString(escapeProse(text))
			break
		}
		b.WriteString(escapeProse(text[:start]))
		end := strings.IndexByte(text[start+1:], '`')
		if end < 0 { // no closing backtick: a literal one
			b.WriteString("\\`")
			text = text[start+1:]
			continue
		}
		b.WriteString(text[start : start+end+2])
		text = text[start+end+2:]
	}
	return b.String()
}

func escapeProse(text string) string {
	var b strings.Builder
	last := 0
	for _, m := range urlPattern.FindAllStringIndex(text, -1) {
		url := trimURL(text[m[0]:m[1]])
		b.WriteString(escapeChars(text[last:m[0]]))
		fmt.Fprintf(&b, "[%s](%s)", escapeChars(url), urlEscaper.Replace(url))
		last = m[0] + len(url)
	}
	b.WriteString(escapeChars(text[last:]))
	return b.String()
}

// urlEscaper encodes what would end a link's address or read as MDX in it.
var urlEscaper = strings.NewReplacer("(", "%28", ")", "%29", "{", "%7B", "}", "%7D", "<", "%3C", ">", "%3E")

// trimURL drops the punctuation after a URL in a sentence; a closing
// parenthesis stays when the URL opened one, as in /wiki/A_(b).
func trimURL(url string) string {
	for {
		trimmed := strings.TrimRight(url, ".,;:")
		if strings.HasSuffix(trimmed, ")") && strings.Count(trimmed, "(") < strings.Count(trimmed, ")") {
			trimmed = trimmed[:len(trimmed)-1]
		}
		if trimmed == url {
			return url
		}
		url = trimmed
	}
}

func escapeChars(text string) string {
	runes := []rune(text)
	var b strings.Builder
	for i, r := range runes {
		switch {
		case strings.ContainsRune(`\<>{}*$[]~`, r):
			b.WriteRune('\\')
		case r == '&' && entity.MatchString(string(runes[i+1:])):
			b.WriteRune('\\') // &copy; would be an entity
		case r == '_' && (i == 0 || i+1 == len(runes) || !isWord(runes[i-1]) || !isWord(runes[i+1])):
			b.WriteRune('\\') // node_id is a word; _x_ would be emphasis
		case r == '#' && (i == 0 || runes[i-1] == '\n'):
			b.WriteRune('\\') // a heading at the start of a line
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
