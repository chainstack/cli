package cli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
)

// deploymentOptionColumns are a deployment option's fields as tables show
// them.
var deploymentOptionColumns = []chainstack.Column{
	{Field: "protocol", Label: "PROTOCOL"},
	{Field: "network", Label: "NETWORK"},
	{Field: "features", Label: "INCLUDED"},
	{Field: "cloud", Label: "CLOUD", Wide: true},
	{Field: "region", Label: "REGION", Wide: true},
	{Field: "provider", Label: "PROVIDER", Wide: true},
	{Field: "blockchain", Label: "BLOCKCHAIN", Wide: true},
}

func (a *app) newDeploymentOptionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "deployment-options",
		Aliases: []string{"deploy-options"},
		Short:   "List what the organization can deploy",
		Long: `deployment-options reads what the organization's plan can deploy as a Global
Node: each network, with its blockchain and cloud ids and what its node
provides. nodes create --network deploys from these rows.`,
		Example: `  chainstack deployment-options list
  chainstack deployment-options list --network ethereum-mainnet --fields blockchain,cloud,features`,
		Args: cobra.ArbitraryArgs,
		RunE: groupRunE,
	}
	cmd.AddCommand(a.newDeploymentOptionsListCmd())
	return cmd
}

type deploymentOptionsListOptions struct {
	protocol string
	cloud    string
	network  string
	limit    int
	wide     bool
}

func (a *app) newDeploymentOptionsListCmd() *cobra.Command {
	opts := &deploymentOptionsListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the networks the organization can deploy a Global Node on",
		Long: `list returns one row per network the organization's plan offers on Global
Nodes, which nodes create --network deploys. Each row is the API's JSON,
fields in the API's order; rows for other kinds of node are left out.

Fields: blockchain, cloud, region, provider, protocol, network and features.
region names the network that runs the node, not a place: global1 is the
Chainstack Global Network and global2 the Chainstack Partner Network. Both serve
from locations worldwide, each request from the one closest to the caller.
features, which the terminal table heads INCLUDED, lists what a node from this
option gets with no add-ons: its data (full, archive, extended) and extra APIs
(debug_trace, graphql). Add-ons such as Unlimited Node, Warp or MEV protection
are installed on a node afterwards, in the console. What each value means:
https://docs.chainstack.com/reference/chainstack-platform-api-v2-list-deployment-options
(the API reference; add .md to the URL for markdown).

The API returns every row at once; chainstack applies --protocol, --cloud,
--network and --limit itself, each matching the whole value, ignoring case.

The table shows PROTOCOL, NETWORK and INCLUDED; --wide adds CLOUD, REGION,
PROVIDER and BLOCKCHAIN. JSON and YAML wrap the list as {"schema", "items",
"has_more"}; has_more is true only when --limit left rows out.`,
		Example: `  chainstack deployment-options list --protocol ethereum
  chainstack deployment-options list --network ethereum-mainnet --wide
  chainstack deployment-options list -o json --network ethereum-mainnet --fields blockchain,cloud,features`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runDeploymentOptionsList(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.protocol, "protocol", "", "only this protocol, as in ethereum (default: any protocol)")
	flags.StringVar(&opts.cloud, "cloud", "", "only this cloud id, as in CC-0016 (default: any cloud)")
	flags.StringVar(&opts.network, "network", "",
		"only this network, as in ethereum-mainnet — the values nodes list --network takes (default: any network)")
	addLimitFlag(cmd, &opts.limit, "rows")
	addWideFlag(cmd, &opts.wide)
	return cmd
}

// warnNoSuchNetwork warns that no option is on network, naming the networks
// with close names: an empty list alone doesn't say the name was wrong.
func (a *app) warnNoSuchNetwork(network string, options []*chainstack.Object) {
	names := make([]string, 0, len(options))
	for _, option := range options {
		if v, ok := option.Get("network"); ok {
			names = append(names, chainstack.Display(v))
		}
	}
	if near := closeNames(network, names); len(near) > 0 {
		a.printer().Warning("No deployment option is on %s. Networks with close names: %s.",
			namedNetwork(network), strings.Join(near, ", "))
		return
	}
	a.printer().Warning("No deployment option is on %s. "+
		"Run `chainstack deployment-options list` for the networks the organization can deploy.", namedNetwork(network))
}

// networkWord is what a network name looks like. Anything else, such as an
// API key typed in the wrong place — a key always has a dot — isn't repeated.
var networkWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// namedNetwork is how a message names a network that was typed: quoted when
// it looks like a network name, otherwise not shown.
func namedNetwork(network string) string {
	if networkWord.MatchString(network) {
		return fmt.Sprintf("a network named %q", network)
	}
	return "the network given (not shown, in case it's a secret)"
}

func (a *app) runDeploymentOptionsList(cmd *cobra.Command, opts *deploymentOptionsListOptions) error {
	if err := checkLimit(opts.limit); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	raws, err := a.client(current.APIURL, current.APIKey).DeploymentOptionsRaw(cmd.Context())
	if err != nil {
		return apiError(err, current)
	}
	rows, err := chainstack.ObjectsFromJSON(raws)
	if err != nil {
		return err
	}
	all := make([]*chainstack.Object, 0, len(rows)) // the Global Node options: what nodes create deploys
	for _, option := range rows {
		if provider, _ := option.Get("provider"); slices.Contains(globalProviders, chainstack.Display(provider)) {
			all = append(all, option)
		}
	}
	options := make([]*chainstack.Object, 0, len(all))
	for _, option := range all {
		if matches(option, "protocol", opts.protocol) && matches(option, "cloud", opts.cloud) &&
			matches(option, "network", opts.network) {
			options = append(options, option)
		}
	}
	if len(options) == 0 && strings.TrimSpace(opts.network) != "" {
		if slices.ContainsFunc(all, func(o *chainstack.Object) bool { return matches(o, "network", opts.network) }) {
			// The network is offered: --cloud or --protocol left it out.
			a.printer().Warning("Network %q is offered, but not with the --cloud or --protocol given. "+
				"Run `chainstack deployment-options list --network %s` to see where it is.", opts.network, shellQuote(opts.network))
		} else {
			a.warnNoSuchNetwork(opts.network, all)
		}
	}
	hasMore := opts.limit > 0 && len(options) > opts.limit
	if hasMore {
		options = options[:opts.limit]
	}
	return a.printer().List(options, hasMore, deploymentOptionColumns, opts.wide, "deployment options")
}
