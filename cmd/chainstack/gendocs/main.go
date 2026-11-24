// Command gendocs writes chainstack's command reference for the docs site: one
// MDX page per command, from the text --help prints, and nav.json, the pages'
// navigation entries. `make docs` runs it once per release; the pages are then
// copied into the docs repository.
package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/chainstack/cli/cmd/chainstack/cli"
	"github.com/chainstack/cli/internal/version"
)

var release = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// releaseNote warns when the pages come from a build that isn't a release,
// since the root page names the version.
func releaseNote(v string) string {
	if release.MatchString(v) {
		return ""
	}
	return fmt.Sprintf("%q isn't a release version, and the pages say so; generate the pages you publish from a release tag, such as v0.1.0.", v)
}

func main() {
	out := flag.String("out", "", "the directory to write the pages to; the pages its last run wrote there are replaced (required)")
	base := flag.String("base", "reference/cli", "the pages' path on the docs site, without a leading slash")
	flag.Parse()
	if *out == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: gendocs -out <dir> [-base <path>]")
		os.Exit(2)
	}
	if note := releaseNote(version.Version); note != "" {
		fmt.Fprintln(os.Stderr, "gendocs:", note)
	}
	root := cli.NewRootCmd(cli.IO{Getenv: func(string) string { return "" }})
	n, err := writeDocs(root, *out, strings.Trim(*base, "/"), version.Version)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gendocs:", err)
		os.Exit(1)
	}
	fmt.Printf("Wrote %d pages and nav.json to %s.\n", n, *out)
}
