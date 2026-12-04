package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// nodeDetailsFields are the details keys nodes have today, for --fields on a
// write, which is checked before anything is sent. A key the API adds later
// can be read with nodes get.
var nodeDetailsFields = []string{
	"api_namespaces", "https_endpoint", "wss_endpoint", "beacon_endpoint", "graphql_endpoint",
	"grpc_endpoint", "grpc_x_token", "toncenter_api_v2", "toncenter_api_v3", "toncenter_api_v4",
	"toncenter_api_v4_ws", "solidity_http_api_endpoint", "sidecar_api_endpoint", "info_endpoint",
	"nanoreth_endpoint", "metrics_endpoint",
}

// globalProviders are the deployment-options providers of Global Nodes, which
// --network picks from: each network has one Global option.
var globalProviders = chainstack.GlobalProviders

// createSettleTimeout is how long create looks for its node when the API
// didn't confirm the create, and createSettleInterval how often; tests
// shorten them.
var (
	createSettleTimeout  = 2 * time.Minute
	createSettleInterval = 10 * time.Second
)

// defaultWaitTimeout is how long --wait waits without --timeout.
const defaultWaitTimeout = 10 * time.Minute

// nodeWaitInterval is how often --wait reads the node; tests shorten it.
var nodeWaitInterval = 5 * time.Second

const nodesListHint = "Run `chainstack nodes list` for the organization's node ids."

type nodesCreateOptions struct {
	writeOptions
	name, project, network, blockchain, cloud string
	allowDuplicate, reuseExisting, wait       bool
	timeout                                   time.Duration
	showCredentials                           bool
	existing                                  string // the node --reuse-existing returns, found by the checks
}

func (a *app) newNodesCreateCmd() *cobra.Command {
	opts := &nodesCreateOptions{}
	cmd := &cobra.Command{
		Use:   "create --name <name> --project <PR-…> --network <network>",
		Short: "Create a node",
		Long: `create deploys a Global Node and returns it, with the same fields as nodes
get. --network, as in ethereum-mainnet, names the network: create finds its
Global Node option in deployment-options list and sends its ids. Dedicated
Nodes can't be created through the API. The project id comes
from projects list. A deployment option's features say what the node
provides, such as archive data or debug and trace methods:
https://docs.chainstack.com/reference/chainstack-platform-api-v2-list-deployment-options
The node's endpoints and API namespaces show on it once it exists, in nodes
get. It gets the platform's default add-ons:
https://docs.chainstack.com/docs/add-ons

Before sending, create checks that the project exists, that deployment-options
offers the blockchain and cloud pair, and that no node in the project has the
same name — compared exactly — which stops it unless --allow-duplicate is
passed. A second node is billed, and this check is what catches a create run
twice. It reads every node, so on a large organization it takes a while;
--allow-duplicate skips it.

--reuse-existing makes the name the node's identity: if the project already
has exactly one node with that name, on the network asked for, create returns
it — with --wait, waits for it — and creates nothing. One with the name on
another network is refused as a duplicate, so a task never gets a node it
didn't ask for. Running the same create again, after a failure or
in a re-run CI job, is then safe. Give each task its own name. It doesn't cover
two creates of the same name at the same moment: both can pass the check.

--wait reads the node every 5 seconds until it's running (exit 0), failed
(exit 1), or --timeout passes (exit 2). If the API doesn't confirm the create —
no answer within 2 minutes, a dropped connection, or a server error — create
looks for the node in the project for up to 2 more minutes; with
--allow-duplicate it doesn't. With --reuse-existing, a node it finds by that
name on that network is returned (exit 0). Otherwise it exits 2 with outcome
"unknown", naming the node it found, to check before running create again. Ctrl-C exits 130,
with the same outcome. When the error says whether the node was made isn't
known, wait a few minutes before checking: the API can take minutes to finish
a create. --dry-run runs the checks and prints the request.`,
		Example: `  chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-mainnet
  chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-mainnet --dry-run
  chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-mainnet --wait --show-credentials`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runNodesCreate(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.name, "name", "", "the node's name (required; no default)")
	flags.StringVar(&opts.project, "project", "", "the project id, as in PR-123-456-789 (required; no default)")
	flags.StringVar(&opts.network, "network", "", "the network, as in ethereum-mainnet (required; no default)")
	flags.BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"create it even if a node in the project has this name, skipping the check (default: refuse)")
	flags.BoolVar(&opts.reuseExisting, "reuse-existing", false,
		"if one node in the project already has this name, on this network, return it instead of creating one, so the same create can safely run again (default: refuse)")
	flags.BoolVar(&opts.wait, "wait", false, "wait until the node is running or has failed (default: return once the API accepts it)")
	// The default is applied in runNodesCreate, so --help shows it once, as written here.
	flags.DurationVar(&opts.timeout, "timeout", 0, "how long --wait waits (default: 10m)")
	addShowCredentialsFlag(cmd, &opts.showCredentials)
	addDryRunFlag(cmd, &opts.writeOptions)
	cmd.MarkFlagsMutuallyExclusive("allow-duplicate", "reuse-existing")
	return cmd
}

type nodesUpdateOptions struct {
	writeOptions
	name                            string
	showCredentials, allowDuplicate bool
}

func (a *app) newNodesUpdateCmd() *cobra.Command {
	opts := &nodesUpdateOptions{}
	cmd := &cobra.Command{
		Use:   "update <node-id> --name <name>",
		Short: "Rename a node",
		Long: `update renames a node and returns it, with the same fields as nodes get. A
node's name is the only thing the API lets you change.

A name another node in the project already has is refused: two nodes with one
name can't be told apart, and nodes create --reuse-existing needs exactly one.
--allow-duplicate renames it anyway. The check reads every node, so on a large
organization it takes a while.`,
		Example: `  chainstack nodes update ND-123-456-789 --name eth-prod
  chainstack nodes update ND-123-456-789 --name eth-prod --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runNodesUpdate(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.name, "name", "", "the new name (required; no default)")
	cmd.Flags().BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"rename it even if another node in the project has this name, skipping the check (default: refuse)")
	addShowCredentialsFlag(cmd, &opts.showCredentials)
	addDryRunFlag(cmd, &opts.writeOptions)
	return cmd
}

type nodesDeleteOptions struct {
	writeOptions
	allowConsoleCreated bool
}

func (a *app) newNodesDeleteCmd() *cobra.Command {
	opts := &nodesDeleteOptions{}
	cmd := &cobra.Command{
		Use:     "delete <node-id>",
		Aliases: []string{"rm"},
		Short:   "Delete a node",
		Long: `delete removes a node: it stops, and its endpoints stop answering. It asks for
confirmation in a terminal; elsewhere it needs --yes. --dry-run checks that the
node exists and who created it, and prints the request.

A node that wasn't created with an API key — one someone made in the console,
or one with no recorded creator — is guarded against deletes nobody watches:
in a terminal the prompt says so; with --yes, or with no terminal, it also
needs --allow-console-created, and is otherwise refused with code "protected".
Nodes created with an API key — by chainstack, a script or the MCP server —
are deleted as usual.`,
		Example: `  chainstack nodes delete ND-123-456-789
  chainstack nodes rm ND-123-456-789 --yes
  chainstack nodes delete ND-123-456-789 --yes --allow-console-created`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runNodesDelete(cmd, args[0], opts)
		},
	}
	addDryRunFlag(cmd, &opts.writeOptions)
	addYesFlag(cmd, &opts.writeOptions)
	cmd.Flags().BoolVar(&opts.allowConsoleCreated, "allow-console-created", false,
		"delete it even though it wasn't created with an API key; needed with --yes or without a terminal (default: refuse)")
	return cmd
}

func (a *app) runNodesCreate(cmd *cobra.Command, opts *nodesCreateOptions) error {
	opts.name = strings.TrimSpace(opts.name) // as the API stores it
	opts.network = strings.TrimSpace(opts.network)
	if err := checkCreateFlags(opts); err != nil {
		return err
	}
	if err := checkName("node", opts.name); err != nil {
		return err
	}
	if !cmd.Flags().Changed("timeout") {
		opts.timeout = defaultWaitTimeout
	}
	if opts.wait && opts.timeout <= 0 {
		return chainstack.Invalid("--timeout must be more than 0", "Pass a duration such as 10m, or leave --timeout out.")
	}
	if err := a.checkWriteFields(slices.Concat(chainstack.NodeFields(), nodeDetailsFields)...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	checks, err := a.nodeCreateChecks(cmd, client, current, opts)
	if err != nil {
		return err
	}
	body := cloudapi.NodeCreate{Name: opts.name, Project: opts.project, Blockchain: opts.blockchain, Cloud: opts.cloud}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPost, "/v2/nodes/", body, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	if opts.existing != "" {
		a.printer().Warning("Node %s in %s is already named %q, so it's returned and nothing was created (--reuse-existing).",
			opts.existing, opts.project, opts.name)
		return a.returnExisting(cmd, client, current, opts.existing, opts, false)
	}

	created, err := client.CreateNodeRaw(cmd.Context(), body)
	if err = sentOrUnreadable(created, err); err != nil {
		check := fmt.Sprintf("chainstack nodes list --project %s --name %s", shellQuote(opts.project), shellQuote(opts.name))
		e := writeError(err, current, "", check)
		if e.Outcome != chainstack.OutcomeUnknown {
			return e
		}
		if cmd.Context().Err() != nil { // after Ctrl-C, no time to look
			return interruptedBeforeLooking(e, err, check)
		}
		if opts.allowDuplicate {
			// With --allow-duplicate there's no list of the nodes there before to
			// tell them apart.
			if !accepted(err) {
				e.Hint = waitThenCheck(check)
			}
			return e
		}
		a.printer().Warning("The API didn't confirm the create. Looking for a node named %q in %s for up to %s.",
			opts.name, opts.project, durationText(createSettleTimeout))
		appeared, looked := a.nodeAppeared(cmd, client, opts)
		ids := idsOf(appeared)
		found, checkable := "", false
		if len(appeared) == 1 {
			found, checkable = appeared[0].ID, appeared[0].known()
		}
		switch {
		case cmd.Context().Err() != nil:
			// Ctrl-C ended the search early, so it says nothing about the node.
			return interruptedSearch(e, err, "node", check, ids)
		case found != "" && !checkable:
			// It may be the node, but nothing shows it runs on what was asked
			// for, so it's never returned, as the duplicate check refuses it.
			e.ResourceID = found
			e.Message += fmt.Sprintf("; a node named %q appeared in the project after it: %s, but the node list doesn't say what it runs on",
				opts.name, found)
			e.Hint = "Run `chainstack nodes get " + shellQuote(found) + "` to check it. Don't run create again."
		case found != "" && opts.reuseExisting:
			// The caller made the name the node's identity, so the node with
			// that name is the one asked for, whoever's create made it.
			a.printer().Warning("Node %s named %q appeared in %s after the create was sent; returning it (--reuse-existing).",
				found, opts.name, opts.project)
			return a.returnExisting(cmd, client, current, found, opts, true)
		case found != "":
			// It may be another caller's with the same name, so it's named for
			// the caller to check, never reported as created.
			e.ResourceID = found
			e.Message += fmt.Sprintf("; a node named %q appeared in the project after it: %s, probably this one", opts.name, found)
			e.Hint = "Run `chainstack nodes get " + shellQuote(found) + "` to check it, or run the same create with " +
				"--reuse-existing to use it. Don't run create again without one of them."
		case len(ids) > 1:
			e.Message += fmt.Sprintf("; %d nodes named %q appeared in the project after it: %s, so which is this one isn't known",
				len(ids), opts.name, strings.Join(ids, ", "))
			e.Hint = fmt.Sprintf("Run `chainstack nodes list --project %s --name %s` to check them. Don't run create again.",
				shellQuote(opts.project), shellQuote(opts.name))
		case !looked && accepted(err): // the API said yes: keep its "don't run this again"
			e.Message += "; looking for the node failed too"
		case !looked:
			e.Message += "; looking for the node failed too, so whether it was made isn't known"
			e.Hint = waitThenCheck(check)
		case accepted(err):
			// The API said yes: a create run again now would make a second node.
			e.Message += fmt.Sprintf("; no node named %q has appeared in the project yet, after %s",
				opts.name, durationText(createSettleTimeout))
			e.Hint = fmt.Sprintf("Don't run the create again yet: run `chainstack nodes list --project %s --name %s` in a few minutes to find the node.",
				shellQuote(opts.project), shellQuote(opts.name))
		default:
			e.Message += fmt.Sprintf("; no node named %q appeared in the project within %s, so it probably wasn't made",
				opts.name, durationText(createSettleTimeout))
			e.Hint = "Run the same create with --reuse-existing to try again safely: it returns the node if it appears after all."
		}
		return e
	}
	id := idOf(created)
	a.printer().Success("Created node %s.", id)
	return a.finishCreate(cmd, client, current, id, created, opts, "the node was created as "+id)
}

// returnExisting is create's result when a node with the name is already
// there and --reuse-existing asked for it: the node, waited for with --wait.
// unconfirmed says it appeared after a create the API didn't confirm.
func (a *app) returnExisting(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string,
	opts *nodesCreateOptions, unconfirmed bool,
) error {
	node, err := client.GetNodeRaw(cmd.Context(), id)
	if err != nil {
		if cmd.Context().Err() != nil {
			return interruptedReturning("node", id, unconfirmed)
		}
		e := apiError(err, current)
		e.ResourceID = id
		return e
	}
	return a.finishCreate(cmd, client, current, id, node, opts, "node "+id+" was found")
}

// finishCreate waits for a node with --wait, then prints it.
func (a *app) finishCreate(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string,
	node json.RawMessage, opts *nodesCreateOptions, what string,
) error {
	var err error
	if opts.wait {
		if node, err = a.waitForNode(cmd.Context(), client, current, id, opts.timeout); err != nil {
			return err
		}
	}
	if err := a.printNodeWritten(cmd, client, id, node, opts.showCredentials); err != nil {
		return madeButNotShown(err, what, id, "chainstack nodes get "+shellQuote(id))
	}
	return nil
}

// nodeCreateChecks runs create's read-only checks. --allow-duplicate skips
// the duplicate check, which reads every node.
func (a *app) nodeCreateChecks(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context,
	opts *nodesCreateOptions,
) ([]check, error) {
	exists, err := a.projectExists(cmd, client, current, &opts.project)
	if err != nil {
		return nil, err
	}
	offered, err := a.networkOffered(cmd, client, current, opts)
	if err != nil {
		return nil, err
	}
	checks := []check{exists, offered}
	switch {
	case opts.allowDuplicate:
		checks = append(checks, info("duplicate", "skipped: --allow-duplicate"))
	case exists.err == nil:
		named, err := a.nodesNamed(cmd, client, opts.project, opts.name)
		if err != nil {
			return nil, apiError(err, current)
		}
		before := idsOf(named)
		switch {
		case len(before) == 0:
			checks = append(checks, passed("duplicate", fmt.Sprintf("no node in %s is named %q", opts.project, opts.name)))
		case opts.reuseExisting && len(before) == 1 && opts.blockchain != "" && (opts.differs(named[0]) || !named[0].known()):
			// Returning it would hand back a node on another network as the one
			// asked for — a mainnet endpoint for a testnet task — or one that
			// can't be checked.
			checks = append(checks, failed("duplicate", &chainstack.Error{
				Code: chainstack.CodeDuplicate,
				Message: fmt.Sprintf("%s in %s is already named %q, but %s; --reuse-existing returns only a node like the one asked for",
					before[0], opts.project, opts.name, opts.unlike(named[0])),
				Hint:       "Pick another name, or check that node with `chainstack nodes get " + shellQuote(before[0]) + "`.",
				ResourceID: before[0],
				Exit:       chainstack.ExitInvalid,
			}))
		case opts.reuseExisting && len(before) == 1:
			opts.existing = before[0]
			checks = append(checks, info("duplicate",
				fmt.Sprintf("%s is already named %q: --reuse-existing returns it, and nothing is sent", before[0], opts.name)))
		case opts.reuseExisting:
			checks = append(checks, failed("duplicate", &chainstack.Error{
				Code: chainstack.CodeDuplicate,
				Message: fmt.Sprintf("%d nodes in %s are named %q: %s; --reuse-existing needs exactly one",
					len(before), opts.project, opts.name, strings.Join(before, ", ")),
				Hint:       "Check them with `chainstack nodes get <id>`, or use another name.",
				ResourceID: before[0],
				Exit:       chainstack.ExitInvalid,
			}))
		default:
			checks = append(checks, failed("duplicate", &chainstack.Error{
				Code:    chainstack.CodeDuplicate,
				Message: fmt.Sprintf("a node in %s is already named %q: %s", opts.project, opts.name, before[0]),
				Hint: "Pass --reuse-existing to get the existing node from this command, pick another name, " +
					"or pass --allow-duplicate to create a second one.",
				ResourceID: before[0],
				Exit:       chainstack.ExitInvalid,
			}))
		}
	}
	checks = append(checks, info("default_add_ons", "the node gets the platform's default add-ons; see https://docs.chainstack.com/docs/add-ons"))
	return checks, nil
}

// checkCreateFlags checks create's required flags: --name, --project and
// --network.
func checkCreateFlags(opts *nodesCreateOptions) error {
	var missing, fixes []string
	if opts.name == "" {
		missing = append(missing, "--name")
		fixes = append(fixes, "--name with a name for the node")
	}
	if strings.TrimSpace(opts.project) == "" {
		missing = append(missing, "--project")
		fixes = append(fixes, "--project with an id from `chainstack projects list`")
	}
	if opts.network == "" {
		missing = append(missing, "--network")
		fixes = append(fixes, "--network with a network from `chainstack deployment-options list`")
	}
	if len(missing) > 0 {
		return chainstack.Invalid(strings.Join(missing, ", ")+" required", "Pass "+andList(fixes)+".")
	}
	return cleanID("project", "chainstack projects list", &opts.project)
}

// orList joins items as a sentence does: "a", "a or b", "a, b or c".
func orList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// andList joins items as a sentence does: "a", "a and b", "a, b and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// networkOffered finds a network's Global option in deployment-options — one
// per network — and sets the request's ids to it. A network with no Global
// option, or more than one, is refused with what's there.
func (a *app) networkOffered(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, opts *nodesCreateOptions) (check, error) {
	options, err := client.DeploymentOptionsRaw(cmd.Context())
	if err != nil {
		return check{}, apiError(err, current)
	}
	type option struct{ Blockchain, Cloud, Network, Region, Provider string }
	var global, other []option
	var networks []string
	for _, raw := range options {
		var o option
		if json.Unmarshal(raw, &o) == nil {
			networks = append(networks, o.Network)
		}
		if !strings.EqualFold(o.Network, opts.network) {
			continue
		}
		if slices.Contains(globalProviders, o.Provider) {
			global = append(global, o)
		} else {
			other = append(other, o)
		}
	}
	describe := func(options []option) string {
		parts := make([]string, 0, len(options))
		for _, o := range options {
			parts = append(parts, fmt.Sprintf("%s on %s (%s)", o.Blockchain, o.Cloud, o.Region))
		}
		return strings.Join(parts, ", ")
	}
	switch {
	case len(global) == 1:
		o := global[0]
		opts.network, opts.blockchain, opts.cloud = o.Network, o.Blockchain, o.Cloud
		return passed("offered", fmt.Sprintf("%s on Global Nodes: %s on %s, %s", o.Network, o.Blockchain, o.Cloud, o.Region)), nil
	case len(global) > 1:
		// One Global option per network is the platform's rule; two can't be
		// told apart, so nothing is guessed.
		return failed("offered", chainstack.Invalid(
			fmt.Sprintf("%s has %d Global Node options: %s", opts.network, len(global), describe(global)),
			"A network has one Global Node option; report this to Chainstack support.")), nil
	case len(other) > 0:
		return failed("offered", chainstack.Invalid(
			fmt.Sprintf("%s isn't offered on Global Nodes", opts.network),
			"Run `chainstack deployment-options list` for the networks your plan offers on Global Nodes.")), nil
	}
	hint := "Run `chainstack deployment-options list` for the networks your plan offers."
	if near := closeNames(opts.network, networks); len(near) > 0 {
		hint = "Networks with close names: " + strings.Join(near, ", ") + ". " + hint
	}
	return failed("offered", chainstack.Invalid(
		fmt.Sprintf("deployment-options doesn't offer %s to the organization", namedNetwork(opts.network)), hint)), nil
}

// namedNode is a node found by its name, with what it runs on: a create with
// --reuse-existing returns it only if that's what the create asks for.
type namedNode struct{ ID, Network, Blockchain, Cloud string }

// nodesNamed returns the nodes in a project named exactly name; the project id
// matches in any case, as the API takes it. The node list takes no filters, so
// it reads every node.
func (a *app) nodesNamed(cmd *cobra.Command, client *cloudapi.Client, project, name string) ([]namedNode, error) {
	ctx, done := a.listProgress(cmd.Context(), "nodes")
	list, err := client.ListNodesRaw(ctx)
	done()
	if err != nil {
		return nil, err
	}
	var found []namedNode
	for _, raw := range list.Items {
		var n struct{ ID, Name, Project string }
		if json.Unmarshal(raw, &n) != nil || n.ID == "" || !strings.EqualFold(n.Project, project) || n.Name != name {
			continue
		}
		found = append(found, namedNode{
			ID:         n.ID,
			Network:    stringField(raw, "network"),
			Blockchain: stringField(raw, "blockchain"),
			Cloud:      stringField(raw, "cloud"),
		})
	}
	return found, nil
}

// stringField is a row's string field, or "" when it's missing or not a
// string: read apart from the name, so a field of an unexpected shape can't
// hide a node from the duplicate check.
func stringField(raw json.RawMessage, key string) string {
	var row map[string]any
	if json.Unmarshal(raw, &row) != nil {
		return ""
	}
	if s, ok := row[key].(string); ok {
		return s
	}
	return ""
}

// idsOf is the nodes' ids, in order.
func idsOf(nodes []namedNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// differs reports whether something the node list gives for n differs from
// the deployment option the create asks for: its blockchain, cloud or
// network, which together are the network and the kind of node. What the
// list doesn't give isn't compared.
func (opts *nodesCreateOptions) differs(n namedNode) bool {
	return (n.Blockchain != "" && !strings.EqualFold(n.Blockchain, opts.blockchain)) ||
		(n.Cloud != "" && !strings.EqualFold(n.Cloud, opts.cloud)) ||
		(n.Network != "" && !strings.EqualFold(n.Network, opts.network))
}

// known reports whether the node list says what network n runs on: its
// network or its blockchain. A cloud alone doesn't say.
func (n namedNode) known() bool {
	return n.Blockchain != "" || n.Network != ""
}

// unlike says how n differs from the node the create asks for, or that the
// node list doesn't say what it runs on.
func (opts *nodesCreateOptions) unlike(n namedNode) string {
	switch {
	case !n.known():
		return "the node list doesn't say what it runs on"
	case n.Network != "" && !strings.EqualFold(n.Network, opts.network):
		return fmt.Sprintf("it runs on %s, not %s", n.Network, opts.network)
	}
	return fmt.Sprintf("it runs on %s as blockchain %s on cloud %s, not as %s's Global Node, %s on %s",
		cmp.Or(n.Network, opts.network), cmp.Or(n.Blockchain, "unknown"), cmp.Or(n.Cloud, "unknown"),
		opts.network, opts.blockchain, opts.cloud)
}

// nodeCreator is who created a node, from v1's creator field.
type nodeCreator int

const (
	creatorUnrecorded nodeCreator = iota // no creator, or v1 doesn't have the node
	creatorConsole                       // a person, in the console
	creatorAPIKey                        // an API key's user: chainstack, a script, the MCP server
)

func (c nodeCreator) String() string {
	switch c {
	case creatorAPIKey:
		return "was created with an API key"
	case creatorConsole:
		return "was created in the console"
	default:
		return "has no recorded creator"
	}
}

// nodeCreatorOf reads who created a node. v1 has the creator; a node v1
// doesn't have counts as unrecorded.
func (a *app) nodeCreatorOf(cmd *cobra.Command, client *cloudapi.Client, id string) (nodeCreator, error) {
	raw, err := client.GetNodeV1Raw(cmd.Context(), id)
	if isNotFound(err) {
		return creatorUnrecorded, nil // v1 not having the node is an answer: no recorded creator
	}
	if err != nil {
		return creatorUnrecorded, err
	}
	var n struct {
		Creator *struct {
			Email string `json:"email"`
		} `json:"creator"`
	}
	if json.Unmarshal(raw, &n) != nil || n.Creator == nil || n.Creator.Email == "" {
		return creatorUnrecorded, nil //nolint:nilerr // a creator that can't be read is guarded like a missing one
	}
	if strings.HasSuffix(strings.ToLower(n.Creator.Email), chainstack.APIUserDomain) {
		return creatorAPIKey, nil
	}
	return creatorConsole, nil
}

// creatorCheck guards a node not created with an API key against a delete
// nobody watches: one with --yes, or with no terminal to ask in, needs
// --allow-console-created. In a terminal the prompt says who created it.
func (a *app) creatorCheck(id string, creator nodeCreator, opts *nodesDeleteOptions) check {
	switch {
	case creator == creatorAPIKey:
		return passed("creator", id+" "+creator.String())
	case opts.allowConsoleCreated:
		return passed("creator", id+" "+creator.String()+"; --allow-console-created")
	case !opts.yes && a.io.InTTY && a.io.ErrTTY:
		return info("creator", id+" "+creator.String()+"; a delete here asks first")
	}
	return failed("creator", &chainstack.Error{
		Code:       chainstack.CodeProtected,
		Message:    fmt.Sprintf("%s %s, not with an API key, so it isn't deleted without --allow-console-created", id, creator),
		Hint:       "Check it's the node you mean with `chainstack nodes get " + shellQuote(id) + "`, then run the delete again with --allow-console-created.",
		ResourceID: id,
		Exit:       chainstack.ExitInvalid,
	})
}

// nodeAppeared finds the node an unconfirmed create may have made: the one
// node in the project with its name, on the network it asked for,
// since the duplicate check found none before the create. A node with the
// name on another network isn't what the create sent, so it isn't counted. One
// the list gives nothing to compare by is: it could be the node, so next to a
// match the two can't be told apart, as the duplicate check would refuse them.
// The API can hold a create behind the organization's other creates, so it
// looks again every createSettleInterval for createSettleTimeout. It returns
// the nodes it counts as soon as a look finds any — one is the node, several
// can't be told apart —
// and whether the last look worked: an empty look followed by failed ones says
// nothing about a node that appeared in between.
func (a *app) nodeAppeared(cmd *cobra.Command, client *cloudapi.Client, opts *nodesCreateOptions) (appeared []namedNode, looked bool) {
	deadline := time.Now().Add(createSettleTimeout)
	for {
		found, err := a.nodesNamed(cmd, client, opts.project, opts.name)
		looked = err == nil
		if looked {
			appeared = slices.DeleteFunc(found, opts.differs)
			if len(appeared) > 0 {
				return appeared, true
			}
		}
		if !time.Now().Before(deadline) || sleepCtx(cmd.Context(), createSettleInterval) != nil {
			return appeared, looked
		}
	}
}

// waitForNode reads the node every nodeWaitInterval — longer after a 429 —
// until it's running, failed, or the timeout passes, and returns v2's node.
func (a *app) waitForNode(ctx context.Context, client *cloudapi.Client, current chainstack.Context, id string, timeout time.Duration) (json.RawMessage, error) {
	deadline := time.Now().Add(timeout)
	timedOut := &chainstack.Error{
		Code: chainstack.CodeTimeout, ResourceID: id, Exit: chainstack.ExitTransient,
		Message: fmt.Sprintf("node %s exists, but it isn't running after %s", id, timeout),
		Hint:    "Run `chainstack nodes get " + shellQuote(id) + "` to see how it's doing.",
	}
	interrupted := &chainstack.Error{
		Code: chainstack.CodeInterrupted, ResourceID: id, Exit: chainstack.ExitInterrupted,
		Message: fmt.Sprintf("interrupted while waiting: node %s exists, and wasn't running yet", id),
		Hint:    "Run `chainstack nodes get " + shellQuote(id) + "` to see how it's doing.",
	}
	interval := nodeWaitInterval
	grace := max(nodeWaitInterval, time.Second) // so the poll at the deadline gets an answer
	for {
		// A slow read, or a retry's wait after a 429, can't run past the deadline
		// by more than the grace.
		pollCtx, cancel := context.WithDeadline(ctx, deadline.Add(grace))
		node, err := client.GetNodeRaw(pollCtx, id)
		ranOut := errors.Is(pollCtx.Err(), context.DeadlineExceeded)
		cancel()
		var apiErr *cloudapi.APIError
		switch {
		case ctx.Err() != nil: // Ctrl-C
			return nil, interrupted
		case err != nil && ranOut: // the poll itself ran out of time; a real answer is reported as itself
			return nil, timedOut
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests:
			retryAfter := time.Duration(min(apiErr.RetryAfter, 60)) * time.Second
			interval = min(max(interval*2, retryAfter), time.Minute)
		case err != nil:
			e := apiError(err, current)
			e.ResourceID = id
			e.Message = "node " + id + " exists, but reading its status failed: " + e.Message
			e.Hint = "Run `chainstack nodes get " + shellQuote(id) + "` to see how it's doing."
			return nil, e
		default:
			interval = nodeWaitInterval
			switch status := statusOf(node); status {
			case "running":
				return node, nil
			case "failed", "error":
				return nil, &chainstack.Error{
					Code: chainstack.CodeNodeFailed, ResourceID: id, Exit: chainstack.ExitInvalid,
					Message: fmt.Sprintf("node %s exists, but its status is %s", id, status),
					Hint:    "Run `chainstack nodes delete " + shellQuote(id) + "` to remove it, then create it again.",
				}
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, timedOut
		}
		if sleepCtx(ctx, min(interval, left)) != nil {
			return nil, interrupted
		}
	}
}

func (a *app) runNodesUpdate(cmd *cobra.Command, id string, opts *nodesUpdateOptions) error {
	if err := cleanID("node", "chainstack nodes list", &id); err != nil {
		return err
	}
	opts.name = strings.TrimSpace(opts.name) // as the API stores it
	if opts.name == "" {
		return chainstack.Invalid("--name is required", "Pass the node's new name.")
	}
	if err := checkName("node", opts.name); err != nil {
		return err
	}
	if err := a.checkWriteFields(slices.Concat(chainstack.NodeFields(), nodeDetailsFields)...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	path := "/v2/nodes/" + url.PathEscape(id) + "/"
	checks, err := a.nodeRenameChecks(cmd, client, current, id, opts)
	if err != nil {
		return err
	}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPatch, path, map[string]string{"name": opts.name}, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	if !opts.allowDuplicate && slices.ContainsFunc(checks, func(c check) bool { return c.name == "duplicate" && c.result == "info" }) {
		a.printer().Warning("Node %s's project couldn't be read, so whether another node in it is named %q wasn't checked.", id, opts.name)
	}
	node, err := client.RenameNodeRaw(cmd.Context(), id, opts.name)
	if err = sentOrUnreadable(node, err); err != nil {
		e := writeError(err, current, id, "chainstack nodes get "+shellQuote(id))
		if e.Status == http.StatusNotFound {
			e = notFound(e, "node "+id, nodesListHint)
		}
		return e
	}
	a.printer().Success("Renamed node %s.", id)
	if err := a.printNodeWritten(cmd, client, id, node, opts.showCredentials); err != nil {
		return madeButNotShown(err, "the node was renamed", id, "chainstack nodes get "+shellQuote(id))
	}
	return nil
}

func (a *app) runNodesDelete(cmd *cobra.Command, id string, opts *nodesDeleteOptions) error {
	if err := cleanID("node", "chainstack nodes list", &id); err != nil {
		return err
	}
	if err := a.checkWriteFields("deleted"); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	if opts.dryRun {
		exists, existsErr := a.nodeExists(cmd, client, current, id)
		if existsErr != nil {
			return existsErr
		}
		checks := []check{exists}
		if exists.err == nil {
			creator, creatorErr := a.nodeCreatorOf(cmd, client, id)
			if creatorErr != nil {
				return apiError(creatorErr, current)
			}
			checks = append(checks, a.creatorCheck(id, creator, opts))
		}
		return a.printDryRun(cmd, current, http.MethodDelete, "/v2/nodes/"+url.PathEscape(id)+"/", nil, checks)
	}
	node, err := client.GetNodeRaw(cmd.Context(), id)
	if err != nil {
		e := apiError(err, current)
		if e.Status == http.StatusNotFound {
			e = notFound(e, "node "+id, nodesListHint)
		}
		return e
	}
	creator, err := a.nodeCreatorOf(cmd, client, id)
	if err != nil {
		return apiError(err, current)
	}
	if c := a.creatorCheck(id, creator, opts); c.err != nil {
		return c.err
	}
	question := fmt.Sprintf("Delete node %s (%q)?", id, chainstack.MaskURLs(nameOf(node)))
	if creator != creatorAPIKey {
		question += " It " + creator.String() + ", not with an API key."
	}
	if err := a.confirm(cmd.Context(), question+" It stops, and its endpoints stop answering.", opts.yes); err != nil {
		return err
	}
	if err := client.DeleteNode(cmd.Context(), id); err != nil {
		return writeError(err, current, id, "chainstack nodes get "+shellQuote(id))
	}
	a.printer().Success("Deleted node %s.", id)
	if err := a.printDeleted("Node", "node", id); err != nil {
		return madeButNotShown(err, "the node was deleted", id, "chainstack nodes get "+shellQuote(id))
	}
	return nil
}

// nodeRenameChecks checks a rename: the node exists, and no other node in its
// project has the new name, unless --allow-duplicate.
func (a *app) nodeRenameChecks(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string,
	opts *nodesUpdateOptions,
) ([]check, error) {
	node, err := client.GetNodeRaw(cmd.Context(), id)
	if err != nil {
		e := apiError(err, current)
		if e.Status != http.StatusNotFound {
			return nil, e
		}
		return []check{failed("node_exists", notFound(e, "node "+id, nodesListHint))}, nil
	}
	checks := []check{passed("node_exists", fmt.Sprintf("%s is %q", id, chainstack.MaskURLs(nameOf(node))))}
	if opts.allowDuplicate {
		return append(checks, info("duplicate", "skipped: --allow-duplicate")), nil
	}
	project := projectOf(node)
	if project == "" {
		return append(checks, info("duplicate", "the node's project couldn't be read, so the name wasn't checked")), nil
	}
	named, err := a.nodesNamed(cmd, client, project, opts.name)
	if err != nil {
		return nil, apiError(err, current)
	}
	others := slices.DeleteFunc(idsOf(named), func(other string) bool { return strings.EqualFold(other, id) })
	if len(others) == 0 {
		return append(checks, passed("duplicate", fmt.Sprintf("no other node in %s is named %q", project, opts.name))), nil
	}
	return append(checks, failed("duplicate", &chainstack.Error{
		Code:       chainstack.CodeDuplicate,
		Message:    fmt.Sprintf("another node in %s is already named %q: %s", project, opts.name, others[0]),
		Hint:       "Pick another name, or pass --allow-duplicate to give two nodes the same name.",
		ResourceID: others[0],
		Exit:       chainstack.ExitInvalid,
	})), nil
}

// projectOf is a node's project id, or "" when it can't be read.
func projectOf(node json.RawMessage) string {
	var n struct{ Project string }
	if json.Unmarshal(node, &n) != nil {
		return ""
	}
	return n.Project
}

func (a *app) nodeExists(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string) (check, error) {
	node, err := client.GetNodeRaw(cmd.Context(), id)
	if err == nil {
		return passed("node_exists", fmt.Sprintf("%s is %q", id, chainstack.MaskURLs(nameOf(node)))), nil
	}
	e := apiError(err, current)
	if e.Status != http.StatusNotFound {
		return check{}, e
	}
	return failed("node_exists", notFound(e, "node "+id, nodesListHint)), nil
}

// printNodeWritten prints the Node a write returned: v2's node, with v1's
// fields read now, masked unless showCredentials. A node v1 doesn't have yet —
// just created — gets null for those, with a warning. --fields was checked
// against a node's fields; one this node lacks is null.
func (a *app) printNodeWritten(cmd *cobra.Command, client *cloudapi.Client, id string, v2 json.RawMessage, showCredentials bool) error {
	v1, err := client.GetNodeV1Raw(cmd.Context(), id)
	switch {
	case isNotFound(err):
		v1 = nil
		a.printer().Warning("v1 doesn't have the node yet, so its %s are null; `chainstack nodes get` shows them later.",
			chainstack.NodeV1Fields())
	case err != nil: // the write is done: show the node without v1's fields rather than fail
		v1 = nil
		a.printer().Warning("v1's copy of the node couldn't be read (%s), so its %s are null; `chainstack nodes get` shows them later.",
			apiError(err, chainstack.Context{}).Message, chainstack.NodeV1Fields())
	}
	node, err := chainstack.NodeFrom(v2, v1)
	if err != nil {
		return err
	}
	if !showCredentials {
		if err := chainstack.MaskCredentials(node); err != nil {
			return err
		}
	}
	for _, field := range a.printer().Fields {
		if _, ok := node.Get(field); !ok {
			node.Set(field, nil)
		}
	}
	return a.printer().Resource(node, chainstack.RowsFor(node, nodeColumns))
}

func statusOf(raw json.RawMessage) string {
	var n struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &n) != nil {
		return ""
	}
	return strings.ToLower(n.Status)
}

// durationText is d for a message: "2 minutes", or Go's form, as in "50ms".
func durationText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		if d == time.Minute {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
