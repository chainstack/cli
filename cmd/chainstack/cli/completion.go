package cli

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
)

// completionShells are the shells completion prints a script for.
var completionShells = []string{"bash", "zsh", "fish"}

func (a *app) newCompletionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "completion bash|zsh|fish",
		Short: "Print a shell completion script",
		Long: `completion prints a script for your shell; printing it changes nothing.
Loaded, it makes Tab complete chainstack's commands, flags, and the values some
flags take, such as --order-by, -o and --type. It never calls the API, so ids
and network names aren't completed. Load it once per session, or save it where
your shell loads completions from.`,
		Example: `  # bash, this session
  source <(chainstack completion bash)

  # zsh, every session
  chainstack completion zsh > "${fpath[1]}/_chainstack"

  # fish, every session
  chainstack completion fish > ~/.config/fish/completions/chainstack.fish`,
		ValidArgs: completionShells,
		Args:      completionArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			switch args[0] {
			case "zsh":
				return cmd.Root().GenZshCompletion(out)
			case "fish":
				return cmd.Root().GenFishCompletion(out, true)
			default:
				return cmd.Root().GenBashCompletionV2(out, true)
			}
		},
	}
}

// completionArgs takes exactly one shell. cobra's own check quotes the
// argument it refuses, which could be a secret typed in the wrong place.
func completionArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 1 && slices.Contains(completionShells, args[0]) {
		return nil
	}
	hint := fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath())
	if len(args) != 1 {
		return chainstack.Invalid(fmt.Sprintf("`%s` takes one shell: bash, zsh or fish (got %d arguments)",
			cmd.CommandPath(), len(args)), hint)
	}
	return chainstack.Invalid(fmt.Sprintf("`%s` takes one shell: bash, zsh or fish "+
		"(the argument isn't shown, in case it's a secret)", cmd.CommandPath()), hint)
}
