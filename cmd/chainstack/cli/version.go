package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/version"
)

func (a *app) newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show chainstack's version",
		Long: `version shows chainstack's version, the commit it was built from and the build
date. There's no update check: to upgrade, re-run the installer.`,
		Example: `  chainstack version
  chainstack version -o json --fields version`,
		Args: noArgs,
		RunE: func(*cobra.Command, []string) error {
			ver := strings.TrimPrefix(version.Version, "v")
			obj := chainstack.NewObject().
				Set("version", ver).
				Set("commit", version.Commit).
				Set("build_date", version.BuildDate)
			rows := []chainstack.Row{
				{Field: "version", Label: "VERSION", Value: ver},
				{Field: "commit", Label: "COMMIT", Value: version.Commit},
				{Field: "build_date", Label: "BUILT", Value: version.BuildDate},
			}
			return a.printer().Resource(obj, rows)
		},
	}
}
