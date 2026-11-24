package cli

import (
	"github.com/spf13/cobra"
)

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
		ValidArgs: []string{"bash", "zsh", "fish"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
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
