package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// nodeColumns are a node's fields as tables show them. role, peer on every
// node, is left out of tables; it's in JSON and --fields.
var nodeColumns = []chainstack.Column{
	{Field: "role", Label: "ROLE", Hidden: true},
	{Field: "id", Label: "ID"},
	{Field: "name", Label: "NAME"},
	{Field: "status", Label: "STATUS"},
	{Field: "network", Label: "NETWORK"},
	{Field: "region", Label: "REGION"},
	{Field: "provider", Label: "PROVIDER"},
	{Field: "type", Label: "TYPE", Wide: true},
	{Field: "project", Label: "PROJECT", Wide: true},
	{Field: "client", Label: "CLIENT", Wide: true},
	{Field: "archive", Label: "ARCHIVE", Wide: true},
	{Field: "created_at", Label: "CREATED", Format: chainstack.DateOnly, Wide: true},
	{Field: "creator", Label: "CREATOR", Format: chainstack.CreatorText, Wide: true},
	{Field: "https_endpoint", Label: "HTTPS ENDPOINT", Wide: true},
}

const nodeFieldsHelp = `Fields: id, name, status, project, protocol, network, blockchain, cloud,
region, provider, type (global or dedicated), role, archive, client,
created_at, creator, then each key of the node's details — such as
https_endpoint, wss_endpoint,
grpc_endpoint, grpc_x_token and api_namespaces — then auth_username,
auth_password and auth_key. Some come from the API's v1 node endpoints, which
can be missing a node for a while; until then those fields are null, with a
warning.

A Global Node's region is a network such as global1 (the Chainstack Global
Network) or global2 (the Chainstack Partner Network), which serve from
locations worldwide; it isn't a place. Other nodes' regions name a data center,
as in fra1. status is the health the API sends today; chainstack adds no sync
lag or client version of its own.

creator says who made it: its id, its kind (api_key, console or unknown) and,
for an API key, the key's name. A person's email and name are never shown.

Credentials are masked as ****: auth_password, auth_key, grpc_x_token, and the
token in every endpoint URL. --show-credentials shows them in full.`

func (a *app) newNodesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "nodes",
		Aliases: []string{"node"},
		Short:   "List, show, create, rename and delete nodes",
		Long: `nodes works with the organization's nodes. A node's id looks like
ND-123-456-789. Credentials are masked unless --show-credentials is passed.`,
		Example: `  chainstack nodes list
  chainstack nodes get ND-123-456-789
  chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-sepolia-testnet`,
		Args: cobra.ArbitraryArgs,
		RunE: groupRunE,
	}
	cmd.AddCommand(a.newNodesListCmd(), a.newNodesGetCmd(),
		a.newNodesCreateCmd(), a.newNodesUpdateCmd(), a.newNodesDeleteCmd())
	return cmd
}

type nodesListOptions struct {
	name, status, protocol, network, project, cloud, provider, region, kind, archive string
	orderBy                                                                          string
	limit                                                                            int
	wide, showCredentials                                                            bool
}

func (a *app) newNodesListCmd() *cobra.Command {
	opts := &nodesListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the organization's nodes",
		Long: `list returns the organization's nodes. chainstack applies the filters and
--order-by itself, then --limit. Filters match the whole value, ignoring case;
--name matches part of the name. With --limit and no --order-by, --type or
--archive, it stops reading once that many nodes match, which on a large
organization is much faster; otherwise it reads every page.

` + nodeFieldsHelp + `

The table shows ID, NAME, STATUS, NETWORK, REGION and PROVIDER; --wide adds
TYPE, PROJECT, CLIENT, ARCHIVE, CREATED and HTTPS ENDPOINT. JSON and YAML
wrap the list as {"schema", "items", "has_more"}; has_more is true only when
--limit left nodes out.`,
		Example: `  chainstack nodes list
  chainstack nodes list --network ethereum-mainnet --status running --wide
  chainstack nodes list --json --fields id,name,https_endpoint --show-credentials`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runNodesList(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.name, "name", "", "only nodes whose name contains this text, ignoring case (default: any name)")
	flags.StringVar(&opts.status, "status", "", "only nodes with this status, as in running (default: any status)")
	flags.StringVar(&opts.protocol, "protocol", "", "only this protocol, as in ethereum (default: any protocol)")
	flags.StringVar(&opts.network, "network", "", "only this network, as in ethereum-mainnet (default: any network)")
	flags.StringVar(&opts.project, "project", "", "only nodes in this project id, as in PR-123-456-789 (default: any project)")
	flags.StringVar(&opts.cloud, "cloud", "", "only this cloud id, as in CC-0016 (default: any cloud)")
	flags.StringVar(&opts.provider, "provider", "", "only this provider, as in chainstack_global (default: any provider)")
	flags.StringVar(&opts.region, "region", "", "only this region, as in global1 (default: any region)")
	flags.StringVar(&opts.kind, "type", "", "only Global Nodes (global) or only Dedicated Nodes (dedicated) (default: any type)")
	flags.StringVar(&opts.archive, "archive", "", "only archive nodes (true) or only full nodes (false) (default: both)")
	flags.StringVar(&opts.orderBy, "order-by", "",
		"sort by name or created_at; a leading - reverses, as in -created_at (default: the API's order)")
	addLimitFlag(cmd, &opts.limit, "nodes")
	addWideFlag(cmd, &opts.wide)
	addShowCredentialsFlag(cmd, &opts.showCredentials)
	enumCompletion(cmd, "type", "global", "dedicated")
	enumCompletion(cmd, "archive", "true", "false")
	enumCompletion(cmd, "order-by", "name", "-name", "created_at", "-created_at")
	return cmd
}

type nodesGetOptions struct {
	showCredentials bool
}

func (a *app) newNodesGetCmd() *cobra.Command {
	opts := &nodesGetOptions{}
	cmd := &cobra.Command{
		Use:     "get <node-id>",
		Aliases: []string{"show"},
		Short:   "Show a node",
		Long: `get returns one node by its id, with the same fields as nodes list.

` + nodeFieldsHelp,
		Example: `  chainstack nodes get ND-123-456-789
  chainstack nodes get ND-123-456-789 --json --fields https_endpoint,wss_endpoint --show-credentials`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runNodesGet(cmd, args[0], opts)
		},
	}
	addShowCredentialsFlag(cmd, &opts.showCredentials)
	return cmd
}

func addShowCredentialsFlag(cmd *cobra.Command, show *bool) {
	cmd.Flags().BoolVar(show, "show-credentials", false,
		"show credentials and the tokens in endpoint URLs in full (default: masked as ****)")
}

func (a *app) runNodesList(cmd *cobra.Command, opts *nodesListOptions) error {
	if err := checkLimit(opts.limit); err != nil {
		return err
	}
	if err := checkNodeOrder(opts.orderBy); err != nil {
		return err
	}
	if err := checkNodeKind(opts.kind); err != nil {
		return err
	}
	archive, err := archiveFilter(opts.archive)
	if err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	withV1 := a.nodesNeedV1(opts, archive)
	var nodes []*chainstack.Object
	var hasMore bool
	if opts.limit > 0 && strings.TrimSpace(opts.orderBy) == "" && opts.kind == "" && archive == "" {
		// The first --limit matches in the API's order are the answer, and every
		// filter can be read from v2: stop reading once they're in.
		nodes, hasMore, err = a.listNodesUpTo(cmd.Context(), client, opts, withV1)
	} else {
		nodes, err = a.listAllNodes(cmd.Context(), client, opts, archive, withV1)
		sortNodes(nodes, opts.orderBy)
		if hasMore = opts.limit > 0 && len(nodes) > opts.limit; hasMore {
			nodes = nodes[:opts.limit]
		}
	}
	if err != nil {
		return apiError(err, current)
	}
	if !opts.showCredentials {
		for _, node := range nodes {
			if err := chainstack.MaskCredentials(node); err != nil {
				return err
			}
		}
	}
	return a.printer().List(nodes, hasMore, nodeColumns, opts.wide, "nodes")
}

// nodesNeedV1 reports whether a list needs v1: it shows or filters on a field
// only v1 has — type, role, archive, client, created_at, creator or a
// credential — or it shows an endpoint masked, which takes the node's
// credentials from v1 to mask exactly. Otherwise v1 isn't read at all.
func (a *app) nodesNeedV1(opts *nodesListOptions, archive string) bool {
	if opts.kind != "" || archive != "" || chainstack.IsNodeV1Field(strings.TrimPrefix(strings.TrimSpace(opts.orderBy), "-")) {
		return true
	}
	p := a.printer()
	if len(p.Fields) > 0 {
		return slices.ContainsFunc(p.Fields, func(field string) bool {
			return chainstack.IsNodeV1Field(field) || (!opts.showCredentials && !chainstack.IsPlainNodeField(field))
		})
	}
	switch p.Format {
	case chainstack.FormatJSON, chainstack.FormatYAML: // every field
		return true
	}
	return opts.wide // the table's wide columns include v1's
}

// listAllNodes reads every node — from v2, and from v1 side by side when
// withV1 — and returns the ones the filters match, in the API's order.
func (a *app) listAllNodes(ctx context.Context, client *cloudapi.Client, opts *nodesListOptions, archive string,
	withV1 bool,
) ([]*chainstack.Object, error) {
	var v2, v1 cloudapi.RawList
	readV2 := func(ctx context.Context) (err error) {
		ctx, done := a.listProgress(ctx, "nodes")
		defer done()
		v2, err = client.ListNodesRaw(ctx)
		return err
	}
	v1Gone := false
	var err error
	if withV1 {
		v1Gone, err = readBoth(ctx, readV2,
			func(ctx context.Context) (err error) { v1, err = client.ListNodesV1Raw(ctx); return err })
	} else {
		err = readV2(ctx)
	}
	if err != nil {
		return nil, err
	}
	a.warnIfMiscounted(v2)

	byID := map[string]json.RawMessage{}
	for _, raw := range v1.Items {
		if id := idOf(raw); id != "" {
			byID[id] = raw
		}
	}
	nodes := make([]*chainstack.Object, 0, len(v2.Items))
	missing := 0
	for _, raw := range v2.Items {
		old, ok := byID[idOf(raw)]
		if !ok {
			missing++
		}
		node, err := chainstack.NodeFrom(raw, old)
		if err != nil {
			return nil, err
		}
		if nodeMatches(node, opts, archive) {
			nodes = append(nodes, node)
		}
	}
	switch {
	case !withV1:
	case v1Gone:
		a.printer().Warning("v1's node list answered 404, so every node's %s are null.", chainstack.NodeV1Fields())
	case missing > 0:
		a.warnV1Missing(missing, len(v2.Items))
	}
	return nodes, nil
}

// listNodesUpTo reads v2 only as far as the first --limit matching nodes, and
// one more to know whether there are more; then, when withV1, those nodes'
// v1 fields. Every filter it gets is a v2 field.
func (a *app) listNodesUpTo(ctx context.Context, client *cloudapi.Client, opts *nodesListOptions,
	withV1 bool,
) ([]*chainstack.Object, bool, error) {
	keep := func(raw json.RawMessage) bool {
		node, err := chainstack.NodeFrom(raw, nil)
		return err != nil || nodeMatches(node, opts, "") // an unreadable row is kept, to fail below as a full read does
	}
	progressCtx, done := a.listProgress(ctx, "nodes")
	v2, err := client.ListNodesMatching(progressCtx, keep, opts.limit)
	done()
	if err != nil {
		return nil, false, err
	}
	byID := map[string]json.RawMessage{}
	if withV1 {
		if byID, err = a.nodesV1(ctx, client, v2.Items); err != nil {
			return nil, false, err
		}
	}
	nodes := make([]*chainstack.Object, 0, len(v2.Items))
	missing := 0
	for _, raw := range v2.Items {
		old, ok := byID[idOf(raw)]
		if !ok {
			missing++
		}
		node, err := chainstack.NodeFrom(raw, old)
		if err != nil {
			return nil, false, err
		}
		nodes = append(nodes, node)
	}
	if withV1 && missing > 0 {
		a.warnV1Missing(missing, len(v2.Items))
	}
	return nodes, v2.HasMore, nil
}

// perNodeV1 is the most nodes whose v1 fields are read one node at a time;
// past it, reading v1's whole list costs fewer requests on most organizations.
const perNodeV1 = 10

// nodesV1 returns v1's record of each node in rows, by id: one GET per node,
// side by side, for perNodeV1 nodes or fewer, otherwise v1's whole list. A
// node v1 doesn't have is left out.
func (a *app) nodesV1(ctx context.Context, client *cloudapi.Client, rows []json.RawMessage) (map[string]json.RawMessage, error) {
	byID := map[string]json.RawMessage{}
	if len(rows) > perNodeV1 {
		list, err := client.ListNodesV1Raw(ctx)
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		for _, raw := range list.Items {
			if id := idOf(raw); id != "" {
				byID[id] = raw
			}
		}
		return byID, nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	var first error
	var wg sync.WaitGroup
	for _, raw := range rows {
		id := idOf(raw)
		if id == "" {
			continue
		}
		wg.Go(func() {
			old, err := client.GetNodeV1Raw(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				byID[id] = old
			case isNotFound(err):
			case first == nil:
				first = err
				cancel(cloudapi.ErrNotNeeded)
			}
		})
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	return byID, nil
}

// warnV1Missing is the notice for nodes v1 doesn't have, whose v1 fields are null.
func (a *app) warnV1Missing(missing, total int) {
	a.printer().Warning("%d of %d nodes aren't in v1's list, so their %s are null. "+
		"A node created while the list was read can do this: run the command again to check.",
		missing, total, chainstack.NodeV1Fields())
}

func (a *app) runNodesGet(cmd *cobra.Command, id string, opts *nodesGetOptions) error {
	if err := cleanID("node", "chainstack nodes list", &id); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	var v2, v1 json.RawMessage
	v1Missing, err := readBoth(cmd.Context(),
		func(ctx context.Context) (err error) { v2, err = client.GetNodeRaw(ctx, id); return err },
		func(ctx context.Context) (err error) { v1, err = client.GetNodeV1Raw(ctx, id); return err })
	if err != nil {
		e := apiError(err, current)
		if e.Status == http.StatusNotFound {
			e = notFound(e, "node "+id, nodesListHint)
		}
		return e
	}
	if v1Missing {
		v1 = nil
		a.printer().Warning("v1 doesn't have this node, so its %s are null.", chainstack.NodeV1Fields())
	}
	node, err := chainstack.NodeFrom(v2, v1)
	if err != nil {
		return err
	}
	if !opts.showCredentials {
		if err := chainstack.MaskCredentials(node); err != nil {
			return err
		}
	}
	return a.printer().Resource(node, chainstack.RowsFor(node, nodeColumns))
}

// readBoth runs a v2 read and a v1 read side by side. Either one's error
// cancels the other, which isn't logged as a failure, and is returned —
// except v1's 404, v1 not having what was asked for, which readBoth reports as
// v1Missing.
func readBoth(ctx context.Context, readV2, readV1 func(context.Context) error) (v1Missing bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var v1Err error
	var wg sync.WaitGroup
	wg.Go(func() {
		if v1Err = readV1(ctx); v1Err != nil && !isNotFound(v1Err) {
			cancel(cloudapi.ErrNotNeeded)
		}
	})
	if err = readV2(ctx); err != nil {
		cancel(cloudapi.ErrNotNeeded)
	}
	wg.Wait()
	v1Failed := v1Err != nil && !isNotFound(v1Err)
	switch {
	case v1Failed && (err == nil || errors.Is(err, cloudapi.ErrNotNeeded) || errors.Is(err, context.Canceled)): // v1 failed first, or alone
		return false, v1Err
	case err != nil:
		return false, err
	}
	return isNotFound(v1Err), nil
}

// checkNodeKind checks --type: global or dedicated, in any case, or none.
func checkNodeKind(kind string) error {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "global", "dedicated":
		return nil
	}
	return chainstack.Invalid("--type must be global or dedicated",
		"Pass --type global for Global Nodes, --type dedicated for Dedicated Nodes, or leave it out.")
}

// archiveFilter reads --archive: "" for any node, else true or false.
func archiveFilter(value string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(value)); v {
	case "":
		return "", nil
	case "true", "false":
		return v, nil
	}
	return "", chainstack.Invalid("--archive must be true or false",
		"Pass --archive true for archive nodes, --archive false for full nodes, or leave it out.")
}

func checkNodeOrder(orderBy string) error {
	switch strings.TrimPrefix(strings.TrimSpace(orderBy), "-") {
	case "", "name", "created_at":
		return nil
	}
	return chainstack.Invalid("--order-by must be name or created_at",
		"Pass name or created_at, with a leading - to reverse, as in -created_at.")
}

func nodeMatches(node *chainstack.Object, opts *nodesListOptions, archive string) bool {
	if archive != "" && !matches(node, "archive", map[string]string{"true": "yes", "false": "no"}[archive]) {
		return false
	}
	return contains(node, "name", opts.name) &&
		matches(node, "status", opts.status) && matches(node, "protocol", opts.protocol) &&
		matches(node, "network", opts.network) && matches(node, "project", opts.project) &&
		matches(node, "cloud", opts.cloud) && matches(node, "provider", opts.provider) &&
		matches(node, "region", opts.region) && matches(node, "type", opts.kind)
}

// contains reports whether an object's field contains want, ignoring case. An
// empty want matches everything.
func contains(obj *chainstack.Object, field, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	value, _ := obj.Get(field)
	return strings.Contains(strings.ToLower(chainstack.Display(value)), strings.ToLower(want))
}

// sortNodes sorts by name (ignoring case) or created_at (as a time), in place;
// a leading - reverses. Nodes without the field go last either way, and ties
// keep the API's order.
func sortNodes(nodes []*chainstack.Object, orderBy string) {
	orderBy = strings.TrimSpace(orderBy)
	if orderBy == "" {
		return
	}
	field := strings.TrimPrefix(orderBy, "-")
	reverse := field != orderBy
	key := func(node *chainstack.Object) (string, bool) {
		value, _ := node.Get(field)
		s := chainstack.Display(value)
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && field == "created_at" {
			s = t.UTC().Format("2006-01-02T15:04:05.000000000") // sorts as text: same width, one zone
		}
		return strings.ToLower(s), s != "-"
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		a, aOK := key(nodes[i])
		b, bOK := key(nodes[j])
		switch {
		case aOK != bOK:
			return aOK
		case reverse:
			return a > b
		default:
			return a < b
		}
	})
}

// idOf is a resource's id, or "" when it has none.
func idOf(raw json.RawMessage) string {
	var n struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &n) != nil {
		return ""
	}
	return n.ID
}

// notFound words a 404 for an id the caller gave — the API's message is its
// framework's default, "No Node matches the given query." — with the hint to
// find the right one.
func notFound(e *chainstack.Error, what, hint string) *chainstack.Error {
	e.Message = what + " wasn't found in this organization"
	e.Hint = hint
	return e
}

func isNotFound(err error) bool {
	var apiErr *cloudapi.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}
