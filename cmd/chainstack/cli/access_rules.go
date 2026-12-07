package cli

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// accessRuleColumns are an access rule's fields as tables show them. The list
// table shows five; the rest show in get and --fields.
var accessRuleColumns = []chainstack.Column{
	{Field: "id", Label: "ID"},
	{Field: "node_id", Label: "NODE", Wide: true},
	{Field: "type", Label: "TYPE"},
	{Field: "value", Label: "VALUE"},
	{Field: "status", Label: "STATUS"},
	{Field: "created_at", Label: "CREATED", Format: chainstack.DateOnly},
	{Field: "updated_at", Label: "UPDATED", Format: chainstack.DateOnly, Wide: true},
}

func (a *app) newAccessRulesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "access-rules",
		Aliases: []string{"access-rule"},
		Short:   "List, show, add, change and delete a node's access rules",
		Long: `access-rules reads and changes the rules that limit who can send requests to
a node's endpoints, by IP address or by the HTTP Origin header. Access rules
are available only on Global Nodes. Every command takes the node id first.

A request must pass the check of each type — ip or origin — that has an active
rule; within a type, matching one rule is enough. With no active rules, the
endpoints accept requests from any IP address and origin.`,
		Example: `  chainstack access-rules list ND-123-456-789
  chainstack access-rules get ND-123-456-789 NAR-123-456-789
  chainstack access-rules create ND-123-456-789 --type ip --value 203.0.113.10`,
		Args: cobra.ArbitraryArgs,
		RunE: groupRunE,
	}
	cmd.AddCommand(a.newAccessRulesListCmd(), a.newAccessRulesGetCmd(), a.newAccessRulesCreateCmd(),
		a.newAccessRulesUpdateCmd(), a.newAccessRulesDeleteCmd(), a.newAccessRulesSetStatusCmd())
	return cmd
}

type accessRulesListOptions struct {
	filter cloudapi.AccessRuleFilter
	limit  int
}

func (a *app) newAccessRulesListCmd() *cobra.Command {
	opts := &accessRulesListOptions{}
	cmd := &cobra.Command{
		Use:   "list <node-id>",
		Short: "List a node's access rules",
		Long: `list returns every access rule on a node, fetching all pages; --limit returns
only the first n. Each rule is the API's JSON, fields in the API's order.

Fields: id, node_id, type, value, status, created_at and updated_at.

The table shows ID, TYPE, VALUE, STATUS and CREATED; --fields picks any fields.
JSON and YAML wrap the list as {"schema", "items", "has_more"}; has_more is
true only when --limit left rules out.`,
		Example: `  chainstack access-rules list ND-123-456-789
  chainstack access-rules list ND-123-456-789 --type ip --status activated
  chainstack access-rules list ND-123-456-789 -o json --fields id,value`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAccessRulesList(cmd, args[0], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.filter.Type, "type", "", "only rules of this type: ip or origin (default: any type)")
	flags.StringVar(&opts.filter.Status, "status", "",
		"only rules with this status: activated or deactivated (default: any status)")
	addLimitFlag(cmd, &opts.limit, "rules")
	enumCompletion(cmd, "type", ruleTypeIP, ruleTypeOrigin)
	enumCompletion(cmd, "status", "activated", "deactivated")
	return cmd
}

func (a *app) newAccessRulesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <node-id> <rule-id>",
		Aliases: []string{"show"},
		Short:   "Show one of a node's access rules",
		Long: `get returns one access rule on a node, as the API's JSON with every field the
API sends.`,
		Example: `  chainstack access-rules get ND-123-456-789 NAR-123-456-789
  chainstack access-rules get ND-123-456-789 NAR-123-456-789 -o json --fields value,status`,
		Args: cobra.ExactArgs(2),
		RunE: a.runAccessRulesGet,
	}
}

func (a *app) runAccessRulesList(cmd *cobra.Command, nodeID string, opts *accessRulesListOptions) error {
	if err := checkLimit(opts.limit); err != nil {
		return err
	}
	if err := cleanID("node", "chainstack nodes list", &nodeID); err != nil {
		return err
	}
	if err := checkRuleFilter(&opts.filter); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	ctx, done := a.listProgress(cmd.Context(), "access rules")
	list, err := a.client(current.APIURL, current.APIKey).ListAccessRulesRaw(ctx, nodeID, opts.filter, opts.limit)
	done()
	if err != nil {
		return accessRulesError(err, current)
	}
	a.warnIfMiscounted(list)
	// What a node's rules mean for its endpoints, said where a person reads the
	// list; only of the whole list, as a filtered one doesn't show every rule.
	whole := opts.filter.Type == "" && opts.filter.Status == "" && !list.HasMore
	if whole && len(list.Items) == 0 && (a.printer().Format == chainstack.FormatTable || a.printer().Format == chainstack.FormatMarkdown) {
		a.printer().Info("No access rules on %s: its endpoints accept requests from any IP address and origin.", nodeID)
		return nil
	}
	if err := a.printList(list.Items, list.HasMore, accessRuleColumns, false, "access rules"); err != nil {
		return err
	}
	if whole && len(list.Items) > 0 && !anyActive(list.Items) {
		a.printer().Info("None of these rules is active, so the endpoints accept requests from any IP address and origin.")
	}
	return nil
}

// anyActive reports whether any of a node's rules is activated.
func anyActive(rules []json.RawMessage) bool {
	for _, raw := range rules {
		var r struct{ Status string }
		if json.Unmarshal(raw, &r) == nil && strings.EqualFold(r.Status, "activated") {
			return true
		}
	}
	return false
}

func (a *app) runAccessRulesGet(cmd *cobra.Command, args []string) error {
	if err := cleanID("node", "chainstack nodes list", &args[0]); err != nil {
		return err
	}
	if err := cleanID("rule", "chainstack access-rules list "+shellQuote(args[0]), &args[1]); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	rule, err := a.client(current.APIURL, current.APIKey).GetAccessRuleRaw(cmd.Context(), args[0], args[1])
	if err != nil {
		e := accessRulesError(err, current)
		if e.Status == http.StatusNotFound {
			e = notFound(e, "access rule "+args[1]+" on node "+args[0],
				"Run `chainstack access-rules list "+shellQuote(args[0])+"` for the node's rule ids.")
		}
		return e
	}
	return a.printResource(rule, accessRuleColumns)
}

// accessRulesError is apiError with the usual reason for a 403: the node
// doesn't have access rules.
func accessRulesError(err error, current chainstack.Context) *chainstack.Error {
	e := apiError(err, current)
	if e.Status == http.StatusForbidden {
		e.Hint = "Access rules are available only on Global Nodes, and the organization's plan must include them."
	}
	return e
}

// checkRuleFilter checks --type and --status before they're sent as a query:
// a value that isn't one of them would only match nothing, and may be an API
// key typed in the wrong place.
func checkRuleFilter(filter *cloudapi.AccessRuleFilter) error {
	var err error
	if strings.TrimSpace(filter.Type) != "" {
		if filter.Type, err = oneOf("--type", filter.Type, ruleTypeIP, ruleTypeOrigin); err != nil {
			return err
		}
	}
	if strings.TrimSpace(filter.Status) != "" {
		if filter.Status, err = oneOf("--status", filter.Status, ruleActivated, ruleDeactivated); err != nil {
			return err
		}
	}
	return nil
}
