package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// accessRuleFields are the fields an access rule has, for --fields on a
// write, which is checked before anything is sent.
var accessRuleFields = []string{"id", "node_id", "type", "value", "status", "created_at", "updated_at"}

const (
	ruleActivated   = "activated"
	ruleDeactivated = "deactivated"
)

type accessRulesCreateOptions struct {
	writeOptions
	ruleType, value               string
	allowDuplicate, reuseExisting bool
}

func (a *app) newAccessRulesCreateCmd() *cobra.Command {
	opts := &accessRulesCreateOptions{}
	cmd := &cobra.Command{
		Use:   "create <node-id> --type ip|origin --value <value>",
		Short: "Add an access rule to a node",
		Long: `create adds an access rule to a node and returns it. A new rule starts
deactivated: it has no effect until update --status activated or set-status
activates it. An ip rule's value is one IPv4 or IPv6 address, not a range; an
origin rule's is a host name without a scheme such as https://, a path or a
space, as in example.com, *.example.com for it and its subdomains, or * for
any origin.

If the node already has a rule of that type for the value, create refuses, so
a create run twice doesn't make two rules for it: --reuse-existing returns that
rule instead, and creates nothing — so the same create can safely run again —
and --allow-duplicate adds another anyway.

If the API doesn't confirm the create — no answer in time, a dropped
connection, or a server error — it exits 2 with outcome "unknown". It reads the
node's rules once: with --reuse-existing, a rule with that value that appeared
is returned; otherwise it's named as resource_id, probably this create's, to
check before running create again. --dry-run runs the checks and prints the
request.`,
		Example: `  chainstack access-rules create ND-123-456-789 --type ip --value 203.0.113.10
  chainstack access-rules create ND-123-456-789 --type origin --value '*.example.com' --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAccessRulesCreate(cmd, args[0], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.ruleType, "type", "", "the rule's type: ip or origin (required; no default)")
	flags.StringVar(&opts.value, "value", "", "the IP address or origin to allow (required; no default)")
	flags.BoolVar(&opts.reuseExisting, "reuse-existing", false,
		"if the node has one rule of this type for this value, return it instead of creating one, so the same create can safely run again (default: refuse)")
	flags.BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"create it even if the node already has a rule of this type for this value (default: refuse)")
	cmd.MarkFlagsMutuallyExclusive("reuse-existing", "allow-duplicate")
	addDryRunFlag(cmd, &opts.writeOptions)
	enumCompletion(cmd, "type", ruleTypeIP, ruleTypeOrigin)
	return cmd
}

type accessRulesUpdateOptions struct {
	writeOptions
	value, status  string
	allowDuplicate bool
}

func (a *app) newAccessRulesUpdateCmd() *cobra.Command {
	opts := &accessRulesUpdateOptions{}
	cmd := &cobra.Command{
		Use:   "update <node-id> <rule-id> [--value <value>] [--status activated|deactivated]",
		Short: "Change an access rule's value, or activate or deactivate it",
		Long: `update changes an access rule's value, its status, or both, and returns the
rule. A rule's type can't change: delete the rule and create another. If
another of the node's rules of that type has the new value, update refuses, as
create does; --allow-duplicate sets it anyway.

--status deactivated asks for confirmation in a terminal; elsewhere it needs
--yes. When the rule is the node's last active one of its type, the prompt
says so: the node's endpoints then stop checking that type. A warning after
the change says when it turned a check off, or on: activating the first
origin rule makes the endpoints refuse requests without an Origin header,
which server-side code and curl usually don't send. A new --value on an active
rule also stops allowing the old one, unless another active rule has it, and
a warning names it. --dry-run checks that the rule exists, says what the
change turns on or off, and prints the request.`,
		Example: `  chainstack access-rules update ND-123-456-789 NAR-123-456-789 --status activated
  chainstack access-rules update ND-123-456-789 NAR-123-456-789 --value 198.51.100.24
  chainstack access-rules update ND-123-456-789 NAR-123-456-789 --status deactivated --yes`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAccessRulesUpdate(cmd, args[0], args[1], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.value, "value", "", "the new IP address or origin (default: unchanged)")
	flags.StringVar(&opts.status, "status", "", "activated or deactivated (default: unchanged)")
	flags.BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"set the value even if another of the node's rules of this type has it (default: refuse)")
	addDryRunFlag(cmd, &opts.writeOptions)
	addYesFlag(cmd, &opts.writeOptions)
	enumCompletion(cmd, "status", ruleActivated, ruleDeactivated)
	return cmd
}

func (a *app) newAccessRulesDeleteCmd() *cobra.Command {
	opts := &writeOptions{}
	cmd := &cobra.Command{
		Use:     "delete <node-id> <rule-id>",
		Aliases: []string{"rm"},
		Short:   "Delete an access rule",
		Long: `delete removes an access rule from a node. When the rule is the node's last
active one of its type, the node's endpoints stop checking that type; with no
active rules left, they accept requests from any IP address and origin.

It asks for confirmation in a terminal, saying when the node opens up;
elsewhere it needs --yes. --dry-run checks that the rule exists, says what
deleting it turns off, and prints the request.`,
		Example: `  chainstack access-rules delete ND-123-456-789 NAR-123-456-789
  chainstack access-rules rm ND-123-456-789 NAR-123-456-789 --yes`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAccessRulesDelete(cmd, args[0], args[1], opts)
		},
	}
	addDryRunFlag(cmd, opts)
	addYesFlag(cmd, opts)
	return cmd
}

type accessRulesSetStatusOptions struct {
	writeOptions
	status string
}

func (a *app) newAccessRulesSetStatusCmd() *cobra.Command {
	opts := &accessRulesSetStatusOptions{}
	cmd := &cobra.Command{
		Use:   "set-status <node-id> --status activated|deactivated",
		Short: "Activate or deactivate every access rule on a node",
		Long: `set-status activates or deactivates every access rule on a node, then lists
the node's rules, as access-rules list does. With every rule deactivated, the
node's endpoints accept requests from any IP address and origin.

--status deactivated asks for confirmation in a terminal; elsewhere it needs
--yes. A warning after the change says when it turned a check off or on.
--dry-run reads the node's rules, says what the change turns on or off, and
prints the request.`,
		Example: `  chainstack access-rules set-status ND-123-456-789 --status activated
  chainstack access-rules set-status ND-123-456-789 --status deactivated --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAccessRulesSetStatus(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.status, "status", "", "activated or deactivated (required; no default)")
	addDryRunFlag(cmd, &opts.writeOptions)
	addYesFlag(cmd, &opts.writeOptions)
	enumCompletion(cmd, "status", ruleActivated, ruleDeactivated)
	return cmd
}

func (a *app) runAccessRulesCreate(cmd *cobra.Command, node string, opts *accessRulesCreateOptions) error {
	if err := cleanID("node", "chainstack nodes list", &node); err != nil {
		return err
	}
	ruleType, typeErr := oneOf("--type", opts.ruleType, ruleTypeIP, ruleTypeOrigin)
	if typeErr != nil {
		return typeErr
	}
	value := strings.TrimSpace(opts.value)
	if value == "" {
		return chainstack.Invalid("--value is required", "Pass the IP address or origin the rule allows.")
	}
	if err := checkRuleValue(ruleType, value); err != nil {
		return err
	}
	if err := a.checkWriteFields(accessRuleFields...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	before, listed, err := a.nodeRules(cmd, client, current, node)
	if err != nil {
		return err
	}
	same := sameRules(before, ruleType, value)
	checks := []check{listed}
	var existing *accessRule
	if listed.err == nil { // the rules weren't read: nothing to compare with
		var duplicate check
		duplicate, existing = ruleDuplicateCheck(node, ruleType, value, same, opts)
		checks = append(checks, duplicate)
	}
	if existing == nil {
		checks = append(checks, info("status", "a new rule starts deactivated, and has no effect until it's activated"))
	}
	body := cloudapi.AccessRuleCreate{Type: ruleType, Value: value}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPost, rulesPath(node), body, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	if existing != nil {
		a.printer().Warning("Access rule %s on node %s is already an %s rule for %s, so it's returned and nothing was created (--reuse-existing).",
			existing.ID, node, ruleType, value)
		return a.returnRule(cmd, client, current, node, existing.ID)
	}
	if len(same) > 0 {
		a.printer().Warning("Node %s already has an %s rule for %s: %s; adding another (--allow-duplicate).", node, ruleType, value, same[0].ID)
	}

	rule, err := client.CreateAccessRuleRaw(cmd.Context(), node, body)
	if err = sentOrUnreadable(rule, err); err != nil {
		e := writeError(err, current, "", "chainstack access-rules list "+shellQuote(node))
		if e.Outcome != chainstack.OutcomeUnknown {
			return e
		}
		// A rule that appeared may be another caller's with the same value, so
		// it's named for the caller to check, never reported as created.
		if found := a.ruleCreatedAs(cmd, client, node, body, before); found != "" {
			if opts.reuseExisting && len(same) == 0 {
				// The caller made the value the rule's identity.
				a.printer().Warning("Access rule %s for %s appeared on node %s after the create was sent; returning it (--reuse-existing).",
					found, value, node)
				return a.returnRule(cmd, client, current, node, found)
			}
			e.ResourceID = found
			e.Message += fmt.Sprintf("; a rule allowing %s appeared on the node after it: %s, probably this one", value, found)
			e.Hint = "Run `chainstack access-rules get " + shellQuote(node) + " " + shellQuote(found) + "` to check it, or run the same create with " +
				"--reuse-existing to use it. Don't run create again without one of them."
		}
		return e
	}
	id := idOf(rule)
	if statusOf(rule) == ruleDeactivated {
		a.printer().Success("Created access rule %s on node %s, deactivated: `chainstack access-rules update %s %s --status activated` activates it.",
			id, node, shellQuote(node), shellQuote(id))
	} else {
		a.printer().Success("Created access rule %s on node %s.", id, node)
	}
	if err := a.printWritten(rule, accessRuleColumns); err != nil {
		return madeButNotShown(err, "the access rule was created as "+id, id, "chainstack access-rules get "+shellQuote(node)+" "+shellQuote(id))
	}
	return nil
}

func (a *app) runAccessRulesUpdate(cmd *cobra.Command, node, ruleID string, opts *accessRulesUpdateOptions) error {
	if err := cleanID("node", "chainstack nodes list", &node); err != nil {
		return err
	}
	if err := cleanID("rule", "chainstack access-rules list "+shellQuote(node), &ruleID); err != nil {
		return err
	}
	body := cloudapi.AccessRuleUpdate{}
	if cmd.Flags().Changed("value") {
		value := strings.TrimSpace(opts.value)
		if value == "" {
			return chainstack.Invalid("--value can't be empty", "Pass the new IP address or origin, or leave --value out.")
		}
		body.Value = &value
	}
	if cmd.Flags().Changed("status") {
		status, err := oneOf("--status", opts.status, ruleActivated, ruleDeactivated)
		if err != nil {
			return err
		}
		body.Status = &status
	}
	if body.Value == nil && body.Status == nil {
		return chainstack.Invalid("nothing to change", "Pass --value, --status, or both.")
	}
	if err := a.checkWriteFields(accessRuleFields...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	before, rule, checks, err := a.ruleChecks(cmd, client, current, node, ruleID)
	if err != nil {
		return err
	}
	ruleID = cmp.Or(rule.ID, ruleID)
	if body.Value != nil && rule.ID != "" {
		// The rule's type is known once it's read: still before the write. A
		// type the CLI can't check fails closed, so a dry run never passes a
		// value the write would be refused.
		if rule.Type != ruleTypeIP && rule.Type != ruleTypeOrigin {
			return chainstack.Invalid(fmt.Sprintf("rule %s's type isn't ip or origin, so --value can't be checked; no update was sent", ruleID),
				"Change it in the console, or delete it and create a rule of type ip or origin.")
		}
		if valueErr := checkRuleValue(rule.Type, *body.Value); valueErr != nil {
			return valueErr
		}
		checks = append(checks, ruleValueCheck(node, rule, *body.Value, before, opts.allowDuplicate))
	}
	after := before
	if body.Status != nil {
		after = withStatus(before, rule.ID, *body.Status)
	}
	opens := opened(before, after)
	if rule.ID != "" {
		checks = appendEffect(checks, before, after)
	}
	dropped := ""
	if body.Value != nil {
		dropped = droppedValue(before, rule, *body.Value, after)
	}
	if dropped != "" {
		checks = append(checks, info("value", fmt.Sprintf("%s then no longer allows %s: no other active %s rule has it", node, dropped, rule.Type)))
	}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPatch, rulesPath(node)+url.PathEscape(ruleID)+"/", body, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	if body.Status != nil && *body.Status == ruleDeactivated {
		question := fmt.Sprintf("Deactivate access rule %s (%s) on node %s?", ruleID, describeRule(rule), node)
		if confirmErr := a.confirm(cmd.Context(), question+leaves(opens), opts.yes); confirmErr != nil {
			return confirmErr
		}
	}

	updated, err := client.UpdateAccessRuleRaw(cmd.Context(), node, ruleID, body)
	if err = sentOrUnreadable(updated, err); err != nil {
		e := writeError(err, current, ruleID, "chainstack access-rules get "+shellQuote(node)+" "+shellQuote(ruleID))
		if e.Status == http.StatusNotFound {
			e = notFound(e, fmt.Sprintf("access rule %s on node %s", ruleID, node),
				"Run `chainstack access-rules list "+shellQuote(node)+"` for the node's rule ids.")
		}
		a.warnMaybeChanged(e, node, before, after)
		return e
	}
	a.printer().Success("Updated access rule %s on node %s.", ruleID, node)
	if dropped != "" {
		a.printer().Warning("Node %s no longer allows %s: no other active %s rule has it.", node, dropped, rule.Type)
	}
	if body.Status != nil {
		a.warnEffect(cmd, client, node, before, func(rules []accessRule) []accessRule {
			return withStatus(rules, ruleID, *body.Status)
		})
	}
	if err := a.printWritten(updated, accessRuleColumns); err != nil {
		return madeButNotShown(err, "the access rule was updated", ruleID, "chainstack access-rules get "+shellQuote(node)+" "+shellQuote(ruleID))
	}
	return nil
}

func (a *app) runAccessRulesDelete(cmd *cobra.Command, node, ruleID string, opts *writeOptions) error {
	if err := cleanID("node", "chainstack nodes list", &node); err != nil {
		return err
	}
	if err := cleanID("rule", "chainstack access-rules list "+shellQuote(node), &ruleID); err != nil {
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
	before, rule, checks, err := a.ruleChecks(cmd, client, current, node, ruleID)
	if err != nil {
		return err
	}
	ruleID = cmp.Or(rule.ID, ruleID)
	after := withoutRule(before, rule.ID)
	opens := opened(before, after)
	if rule.ID != "" {
		checks = appendEffect(checks, before, after)
	}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodDelete, rulesPath(node)+url.PathEscape(ruleID)+"/", nil, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	question := fmt.Sprintf("Delete access rule %s (%s) on node %s?", ruleID, describeRule(rule), node)
	if err := a.confirm(cmd.Context(), question+leaves(opens), opts.yes); err != nil {
		return err
	}

	if err := client.DeleteAccessRule(cmd.Context(), node, ruleID); err != nil {
		e := writeError(err, current, ruleID, "chainstack access-rules get "+shellQuote(node)+" "+shellQuote(ruleID))
		a.warnMaybeChanged(e, node, before, after)
		return e
	}
	a.printer().Success("Deleted access rule %s from node %s.", ruleID, node)
	a.warnEffect(cmd, client, node, before, func(rules []accessRule) []accessRule { return withoutRule(rules, ruleID) })
	if err := a.printDeleted("AccessRule", "access rule", ruleID); err != nil {
		return madeButNotShown(err, "the access rule was deleted", ruleID, "chainstack access-rules list "+shellQuote(node))
	}
	return nil
}

func (a *app) runAccessRulesSetStatus(cmd *cobra.Command, node string, opts *accessRulesSetStatusOptions) error {
	if err := cleanID("node", "chainstack nodes list", &node); err != nil {
		return err
	}
	if !cmd.Flags().Changed("status") {
		return chainstack.Invalid("--status is required", "Pass --status activated or --status deactivated.")
	}
	status, statusErr := oneOf("--status", opts.status, ruleActivated, ruleDeactivated)
	if statusErr != nil {
		return statusErr
	}
	if err := a.checkWriteFields(accessRuleFields...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	before, listed, err := a.nodeRules(cmd, client, current, node)
	if err != nil {
		return err
	}
	after := withStatus(before, "", status)
	opens := opened(before, after)
	checks := appendEffect([]check{listed}, before, after)
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPost, rulesPath(node)+"bulk-update-status/", map[string]string{"status": status}, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	if status == ruleDeactivated {
		question := fmt.Sprintf("Deactivate every access rule on node %s (%s)?", node, countActive(before))
		if err := a.confirm(cmd.Context(), question+leaves(opens), opts.yes); err != nil {
			return err
		}
	}

	// The API answers with no body: the rules are read after.
	if err := client.SetAccessRulesStatus(cmd.Context(), node, status); err != nil {
		e := writeError(err, current, node, "chainstack access-rules list "+shellQuote(node))
		a.warnMaybeChanged(e, node, before, after)
		return e
	}
	verb := "Activated"
	if status == ruleDeactivated {
		verb = "Deactivated"
	}
	a.printer().Success("%s every access rule on node %s.", verb, node)
	a.warnEffect(cmd, client, node, before, func(rules []accessRule) []accessRule { return withStatus(rules, "", status) })
	list, listErr := client.ListAccessRulesRaw(cmd.Context(), node, cloudapi.AccessRuleFilter{}, 0)
	if listErr != nil {
		return madeButNotShown(apiError(listErr, current), "every access rule on the node was "+status, node, "chainstack access-rules list "+shellQuote(node))
	}
	rules := rulesOf(list.Items)
	if stale := len(rules) - len(withStatusOnly(rules, status)); stale > 0 {
		a.printer().Warning("%d of the node's access rules don't show %s yet; run `chainstack access-rules list %s` to check again.",
			stale, status, shellQuote(node))
	}
	if err := a.printList(list.Items, false, accessRuleColumns, false, "access rules"); err != nil {
		return madeButNotShown(err, "every access rule on the node was "+status, node, "chainstack access-rules list "+shellQuote(node))
	}
	return nil
}

// accessRule is what the writes read of a node's rules.
type accessRule struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Value  string `json:"value"`
	Status string `json:"status"`
}

func rulesOf(raws []json.RawMessage) []accessRule {
	rules := make([]accessRule, 0, len(raws))
	for _, raw := range raws {
		var r accessRule
		if json.Unmarshal(raw, &r) == nil {
			rules = append(rules, r)
		}
	}
	return rules
}

// nodeRules reads a node's access rules for a write's checks. A node that
// isn't there, or has no access rules — not a Global Node — is a failed
// check; any other failure is the error.
func (a *app) nodeRules(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, node string) ([]accessRule, check, error) {
	list, err := client.ListAccessRulesRaw(cmd.Context(), node, cloudapi.AccessRuleFilter{}, 0)
	if err != nil {
		e := accessRulesError(err, current)
		switch e.Status {
		case http.StatusNotFound:
			e = notFound(e, "node "+node, nodesListHint)
		case http.StatusForbidden:
		default:
			return nil, check{}, e
		}
		return nil, failed("access_rules", e), nil
	}
	rules := rulesOf(list.Items)
	return rules, passed("access_rules", describeRules(node, rules)), nil
}

// ruleChecks reads a node's rules and finds the rule a write changes, matching
// its id in any case, as the API does. The rule is empty when a check failed.
func (a *app) ruleChecks(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, node, ruleID string,
) (rules []accessRule, rule accessRule, checks []check, err error) {
	var listed check
	rules, listed, err = a.nodeRules(cmd, client, current, node)
	if err != nil || listed.err != nil {
		return nil, accessRule{}, []check{listed}, err
	}
	for _, r := range rules {
		if strings.EqualFold(r.ID, ruleID) {
			return rules, r, []check{passed("rule_exists", fmt.Sprintf("%s is %s", r.ID, describeRule(r)))}, nil
		}
	}
	return rules, accessRule{}, []check{failed("rule_exists", &chainstack.Error{
		Code:    chainstack.CodeNotFound,
		Message: fmt.Sprintf("node %s has no access rule %s", node, ruleID),
		Hint:    "Run `chainstack access-rules list " + shellQuote(node) + "` for the node's rule ids.",
		Exit:    chainstack.ExitInvalid,
	})}, nil
}

// droppedValue is the value an update --value stops allowing: the rule's old
// one, when the rule is active before and after, and no other active rule of
// its type allows it; "" otherwise.
func droppedValue(before []accessRule, rule accessRule, value string, after []accessRule) string {
	stillActive := slices.ContainsFunc(after, func(r accessRule) bool { return r.ID == rule.ID && r.Status == ruleActivated })
	if rule.ID == "" || rule.Status != ruleActivated || !stillActive || sameValue(rule.Value, value) {
		return ""
	}
	for _, r := range withStatusOnly(before, ruleActivated) {
		if r.ID != rule.ID && r.Type == rule.Type && covers(r, rule.Value) {
			return ""
		}
	}
	return rule.Value
}

// covers reports whether a rule allows value: an IP address as an address; an
// origin by name, with "*" for any origin and "*.example.com" for
// example.com and its subdomains.
func covers(r accessRule, value string) bool {
	if r.Type != ruleTypeOrigin {
		return sameValue(r.Value, value)
	}
	allowed, v := strings.ToLower(r.Value), strings.ToLower(value)
	if base, ok := strings.CutPrefix(allowed, "*."); ok {
		return v == allowed || v == base || strings.HasSuffix(v, "."+base)
	}
	return allowed == "*" || allowed == v
}

// ruleDuplicateCheck is create's check on the node's rules of the type that
// already have the value, and the one --reuse-existing returns instead.
func ruleDuplicateCheck(node, ruleType, value string, same []accessRule, opts *accessRulesCreateOptions) (check, *accessRule) {
	ids := make([]string, 0, len(same))
	for _, r := range same {
		ids = append(ids, r.ID)
	}
	switch {
	case len(same) == 0:
		return passed("duplicate", fmt.Sprintf("no %s rule on %s is for %s", ruleType, node, value)), nil
	case opts.allowDuplicate:
		return info("duplicate", fmt.Sprintf("%s already has an %s rule for %s: %s; --allow-duplicate adds another",
			node, ruleType, value, strings.Join(ids, ", "))), nil
	case opts.reuseExisting && len(same) == 1:
		return info("duplicate", fmt.Sprintf("%s is already an %s rule for %s, %s: --reuse-existing returns it, and nothing is sent",
			same[0].ID, ruleType, value, same[0].Status)), &same[0]
	case opts.reuseExisting:
		return failed("duplicate", &chainstack.Error{
			Code: chainstack.CodeDuplicate,
			Message: fmt.Sprintf("%s has %d %s rules for %s: %s; --reuse-existing needs exactly one",
				node, len(same), ruleType, value, strings.Join(ids, ", ")),
			Hint:       "Run `chainstack access-rules list " + shellQuote(node) + "` to check them, or pass --allow-duplicate to add another.",
			ResourceID: same[0].ID,
			Exit:       chainstack.ExitInvalid,
		}), nil
	}
	return failed("duplicate", &chainstack.Error{
		Code:    chainstack.CodeDuplicate,
		Message: fmt.Sprintf("%s already has an %s rule for %s: %s, %s", node, ruleType, value, same[0].ID, same[0].Status),
		Hint: "Pass --reuse-existing to get the existing rule from this command, " +
			"or --allow-duplicate to add a second one.",
		ResourceID: same[0].ID,
		Exit:       chainstack.ExitInvalid,
	}), nil
}

// ruleValueCheck is update's check that no other rule of the type on the node
// has the new value, unless --allow-duplicate.
func ruleValueCheck(node string, rule accessRule, value string, rules []accessRule, allowDuplicate bool) check {
	others := slices.DeleteFunc(sameRules(rules, rule.Type, value), func(r accessRule) bool { return r.ID == rule.ID })
	switch {
	case len(others) == 0:
		return passed("duplicate", fmt.Sprintf("no other %s rule on %s is for %s", rule.Type, node, value))
	case allowDuplicate:
		return info("duplicate", fmt.Sprintf("%s also has an %s rule for %s: %s; --allow-duplicate sets it anyway",
			node, rule.Type, value, others[0].ID))
	}
	return failed("duplicate", &chainstack.Error{
		Code:       chainstack.CodeDuplicate,
		Message:    fmt.Sprintf("%s already has another %s rule for %s: %s, %s", node, rule.Type, value, others[0].ID, others[0].Status),
		Hint:       "Use that rule, or pass --allow-duplicate to give two rules the same value.",
		ResourceID: others[0].ID,
		Exit:       chainstack.ExitInvalid,
	})
}

// returnRule is create's result when --reuse-existing found the rule: the rule
// as the API has it.
func (a *app) returnRule(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, node, id string) error {
	rule, err := client.GetAccessRuleRaw(cmd.Context(), node, id)
	if err != nil {
		e := accessRulesError(err, current)
		e.ResourceID = id
		return e
	}
	return a.printWritten(rule, accessRuleColumns)
}

// ruleCreatedAs is the id of the rule an unconfirmed create may have made: the
// one rule allowing the value that wasn't there before; "" when there's none,
// more than one, or the rules can't be read.
func (a *app) ruleCreatedAs(cmd *cobra.Command, client *cloudapi.Client, node string, body cloudapi.AccessRuleCreate, before []accessRule) string {
	list, err := client.ListAccessRulesRaw(cmd.Context(), node, cloudapi.AccessRuleFilter{}, 0)
	if err != nil {
		return ""
	}
	var found []string
	for _, r := range sameRules(rulesOf(list.Items), body.Type, body.Value) {
		if !slices.ContainsFunc(before, func(b accessRule) bool { return b.ID == r.ID }) {
			found = append(found, r.ID)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// sameRules are the rules of a type that allow value: IP addresses compared as
// addresses, so 2001:DB8::1 is 2001:db8::1, and origins ignoring case.
func sameRules(rules []accessRule, ruleType, value string) []accessRule {
	var same []accessRule
	for _, r := range rules {
		if r.Type == ruleType && sameValue(r.Value, value) {
			same = append(same, r)
		}
	}
	return same
}

func sameValue(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	if errX == nil && errY == nil {
		return x == y
	}
	return strings.EqualFold(a, b)
}

// withStatus is rules with one rule's status changed, or every rule's when id
// is "".
func withStatus(rules []accessRule, id, status string) []accessRule {
	changed := make([]accessRule, len(rules))
	for i, r := range rules {
		if id == "" || r.ID == id {
			r.Status = status
		}
		changed[i] = r
	}
	return changed
}

func withoutRule(rules []accessRule, id string) []accessRule {
	var kept []accessRule
	for _, r := range rules {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	return kept
}

func withStatusOnly(rules []accessRule, status string) []accessRule {
	var matching []accessRule
	for _, r := range rules {
		if r.Status == status {
			matching = append(matching, r)
		}
	}
	return matching
}

// checksOn says which of the node's checks are on: a type is checked while it
// has an active rule.
func checksOn(rules []accessRule) (ip, origin bool) {
	for _, r := range rules {
		if r.Status == ruleActivated {
			ip = ip || r.Type == ruleTypeIP
			origin = origin || r.Type == ruleTypeOrigin
		}
	}
	return ip, origin
}

// opened says what a change leaves the node with when it turns a check off —
// the last active rule of a type deactivated or deleted — and what the node's
// endpoints then accept; "" when no check turns off. The docs: a request must
// pass the check of every type with an active rule, and with none, any
// request is processed.
func opened(before, after []accessRule) string {
	ipBefore, originBefore := checksOn(before)
	ip, origin := checksOn(after)
	switch {
	case (ipBefore || originBefore) && !ip && !origin:
		return "no active access rules: its endpoints accept requests from any IP address and origin"
	case ipBefore && !ip:
		return "no active IP address rules: its endpoints accept requests from any IP address that sends an allowed Origin header"
	case originBefore && !origin:
		return "no active origin rules: its endpoints accept requests with any Origin header, or none, from an allowed IP address"
	}
	return ""
}

// closed says what a change does when it turns a check on: the first active
// rule of a type.
func closed(before, after []accessRule) string {
	parts := turnedOn(before, after)
	for i, part := range parts {
		parts[i] = "this turns on the node's " + part
	}
	return strings.Join(parts, "; ")
}

// turnedOn are the checks a change turns on, and what the node's endpoints
// then do.
func turnedOn(before, after []accessRule) []string {
	ipBefore, originBefore := checksOn(before)
	ip, origin := checksOn(after)
	var parts []string
	if !ipBefore && ip {
		parts = append(parts, "IP address check: its endpoints accept requests only from an allowed IP address")
	}
	if !originBefore && origin {
		parts = append(parts, "origin check: its endpoints refuse requests without an allowed Origin header, "+
			"which server-side code and curl usually don't send")
	}
	return parts
}

// appendEffect adds, for a dry run, what the change turns on or off, if
// anything.
func appendEffect(checks []check, before, after []accessRule) []check {
	if text := opened(before, after); text != "" {
		return append(checks, info("effect", "this leaves the node with "+text))
	}
	if text := closed(before, after); text != "" {
		return append(checks, info("effect", text))
	}
	return checks
}

// warnEffect warns, after a change to a node's rules, when the node has a check
// off — it's open to more callers — or when the change turned one on — the
// node refuses callers it took before. It reads the rules now, so a change another caller made
// while this one waited at the prompt shows too, and applies this change to
// them, in case the read doesn't show it yet. If they can't be read, it's what
// the change was expected to do.
func (a *app) warnEffect(cmd *cobra.Command, client *cloudapi.Client, node string, before []accessRule,
	change func([]accessRule) []accessRule,
) {
	rules := before
	if list, err := client.ListAccessRulesRaw(cmd.Context(), node, cloudapi.AccessRuleFilter{}, 0); err == nil {
		rules = rulesOf(list.Items)
	}
	after := change(rules)
	if opens := opened(before, after); opens != "" {
		a.printer().Warning("Node %s has %s.", node, opens)
	}
	// Only a check this change turns on is this change's doing: another
	// caller's activation during the prompt isn't.
	own := turnedOn(before, change(before))
	for _, part := range turnedOn(before, after) {
		if slices.Contains(own, part) {
			a.printer().Warning("This turned on node %s's %s.", node, part)
		}
	}
}

// warnMaybeChanged warns, when a change that turns a check off or on may have
// been made, what it did if it was.
func (a *app) warnMaybeChanged(e *chainstack.Error, node string, before, after []accessRule) {
	if e.Outcome != chainstack.OutcomeUnknown {
		return
	}
	if opens := opened(before, after); opens != "" {
		a.printer().Warning("If the change was made, node %s has %s.", node, opens)
	}
	for _, part := range turnedOn(before, after) {
		a.printer().Warning("If the change was made, it turned on node %s's %s.", node, part)
	}
}

// leaves is what a confirmation adds when the change turns a check off.
func leaves(opens string) string {
	if opens == "" {
		return ""
	}
	return " This leaves the node with " + opens + "."
}

func describeRule(r accessRule) string {
	return fmt.Sprintf("%s %s, %s", r.Type, r.Value, r.Status)
}

func describeRules(node string, rules []accessRule) string {
	switch len(rules) {
	case 0:
		return node + " has no access rules"
	case 1:
		return fmt.Sprintf("%s has 1 access rule, %s", node, rules[0].Status)
	}
	return fmt.Sprintf("%s has %d access rules, %d activated", node, len(rules), len(withStatusOnly(rules, ruleActivated)))
}

func countActive(rules []accessRule) string {
	return fmt.Sprintf("%d of %d activated", len(withStatusOnly(rules, ruleActivated)), len(rules))
}

// oneOf trims and lowercases a flag's value and checks it's one of values.
func oneOf(flag, value string, values ...string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, v := range values {
		if value == v {
			return value, nil
		}
	}
	return "", chainstack.Invalid(fmt.Sprintf("%s must be %s", flag, strings.Join(values, " or ")),
		fmt.Sprintf("Pass %s %s.", flag, strings.Join(values, " or ")))
}

// rulesPath is a node's access rules' path, for a dry run's request.
func rulesPath(node string) string {
	return "/v2/nodes/" + url.PathEscape(node) + "/access-rules/"
}
