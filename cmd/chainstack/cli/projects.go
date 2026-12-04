package cli

import (
	"cmp"
	"encoding/json"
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

// projectColumns are a project's fields as tables show them.
var projectColumns = []chainstack.Column{
	{Field: "id", Label: "ID"},
	{Field: "name", Label: "NAME"},
	{Field: "networks", Label: "NETWORKS"},
	{Field: "created_at", Label: "CREATED", Format: chainstack.DateOnly},
	{Field: "description", Label: "DESCRIPTION", Wide: true},
	{Field: "creator", Label: "CREATOR", Format: chainstack.CreatorText, Wide: true},
	// Left over from consortium projects: every project is the same kind now.
	{Field: "type", Label: "TYPE", Hidden: true},
	{Field: "members", Label: "MEMBERS", Hidden: true},
}

func (a *app) newProjectsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "projects",
		Aliases: []string{"project"},
		Short:   "List, show, create, change and delete projects",
		Long: `projects lists, shows, creates, changes and deletes the organization's
projects. A project groups nodes; its id looks like PR-123-456-789.`,
		Example: `  chainstack projects list
  chainstack projects get PR-123-456-789
  chainstack projects create --name staging`,
		Args: cobra.ArbitraryArgs,
		RunE: groupRunE,
	}
	cmd.AddCommand(a.newProjectsListCmd(), a.newProjectsGetCmd(),
		a.newProjectsCreateCmd(), a.newProjectsUpdateCmd(), a.newProjectsDeleteCmd())
	return cmd
}

type projectsListOptions struct {
	filter cloudapi.ProjectFilter
	limit  int
	wide   bool
}

func (a *app) newProjectsListCmd() *cobra.Command {
	opts := &projectsListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the organization's projects",
		Long: `list returns every project in the organization, fetching all pages; --limit
returns only the first n. Each project is the API's JSON, fields in the API's
order, except creator.

Fields: id, name, description, networks, creator and created_at. The JSON
also has type and, on some old projects, members: left over from a kind of
project that can no longer be created, they don't change what a project can do.

creator says who made it: its id, its kind (api_key, console or unknown) and,
for an API key, the key's name. A person's email and name are never shown.

The table shows ID, NAME, NETWORKS and CREATED; --wide adds DESCRIPTION and
CREATOR.

JSON and YAML wrap the list as {"schema", "items", "has_more"}; has_more is
true only when --limit left projects out.`,
		Example: `  chainstack projects list
  chainstack projects list --name prod --order-by -created_at
  chainstack projects list -o json --fields id,name`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runProjectsList(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.filter.Name, "name", "",
		"only projects whose name contains this text, ignoring case (default: any name)")
	flags.StringVar(&opts.filter.OrderBy, "order-by", "",
		"sort by name or created_at; a leading - reverses, as in -created_at (default: the API's order)")
	addLimitFlag(cmd, &opts.limit, "projects")
	addWideFlag(cmd, &opts.wide)
	enumCompletion(cmd, "order-by", "name", "-name", "created_at", "-created_at")
	return cmd
}

func (a *app) newProjectsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <project-id>",
		Aliases: []string{"show"},
		Short:   "Show a project",
		Long: `get returns one project by its id, as the API's JSON with every field the API
sends, except creator: its id, its kind (api_key, console or unknown) and, for
an API key, the key's name, never a person's email or name.`,
		Example: `  chainstack projects get PR-123-456-789
  chainstack projects get PR-123-456-789 -o json --fields name,networks`,
		Args: cobra.ExactArgs(1),
		RunE: a.runProjectsGet,
	}
}

func (a *app) runProjectsList(cmd *cobra.Command, opts *projectsListOptions) error {
	if err := checkLimit(opts.limit); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	ctx, done := a.listProgress(cmd.Context(), "projects")
	list, err := a.client(current.APIURL, current.APIKey).ListProjectsRaw(ctx, opts.filter, opts.limit)
	done()
	if err != nil {
		return apiError(err, current)
	}
	a.warnIfMiscounted(list)
	return a.printList(list.Items, list.HasMore, projectColumns, opts.wide, "projects")
}

func (a *app) runProjectsGet(cmd *cobra.Command, args []string) error {
	if err := cleanID("project", "chainstack projects list", &args[0]); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	project, err := a.client(current.APIURL, current.APIKey).GetProjectRaw(cmd.Context(), args[0])
	if err != nil {
		e := apiError(err, current)
		if e.Status == http.StatusNotFound {
			e = notFound(e, "project "+args[0], projectsListHint)
		}
		return e
	}
	return a.printResource(project, projectColumns)
}

const projectsListHint = "Run `chainstack projects list` for the organization's project ids."

// projectFields are the fields a project can have, for --fields on a write,
// which is checked before anything is sent.
var projectFields = []string{"id", "name", "description", "type", "members", "networks", "creator", "created_at"}

type projectsCreateOptions struct {
	writeOptions
	name, description             string
	allowDuplicate, reuseExisting bool
}

func (a *app) newProjectsCreateCmd() *cobra.Command {
	opts := &projectsCreateOptions{}
	cmd := &cobra.Command{
		Use:   "create --name <name>",
		Short: "Create a project",
		Long: `create makes a project and returns it. A name already in use is refused, so
a create run twice doesn't make two projects nobody can tell apart:
--reuse-existing returns the one project with the name instead, and creates
nothing — so the same create can safely run again — and --allow-duplicate
creates another anyway.

If the API doesn't confirm the create — no answer within 2 minutes, a dropped
connection, or a server error — create looks for a new project with the name
for up to 2 more minutes. With --reuse-existing, one that appears is returned
(exit 0). Otherwise it exits 2 with outcome "unknown": the project may or may
not exist, and one that appeared is named as resource_id, probably this
create's, to check before running create again. Ctrl-C exits 130, with the
same outcome. When the error says whether the project was made isn't known,
wait a few minutes before checking. --dry-run says whether the name is in use
and prints the request.`,
		Example: `  chainstack projects create --name staging
  chainstack projects create --name staging --description "CI nodes" --dry-run`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runProjectsCreate(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.name, "name", "", "the project's name (required; no default)")
	flags.StringVar(&opts.description, "description", "", "the project's description (default: none)")
	flags.BoolVar(&opts.reuseExisting, "reuse-existing", false,
		"if one project already has this name, return it instead of creating one, so the same create can safely run again (default: refuse)")
	flags.BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"create it even if a project already has this name (default: refuse)")
	cmd.MarkFlagsMutuallyExclusive("reuse-existing", "allow-duplicate")
	addDryRunFlag(cmd, &opts.writeOptions)
	return cmd
}

type projectsUpdateOptions struct {
	writeOptions
	name, description string
	allowDuplicate    bool
}

func (a *app) newProjectsUpdateCmd() *cobra.Command {
	opts := &projectsUpdateOptions{}
	cmd := &cobra.Command{
		Use:   "update <project-id> [--name <name>] [--description <text>]",
		Short: "Rename a project or change its description",
		Long: `update changes a project's name, its description, or both, and returns the
project. Pass at least one; --description "" clears the description. A name
another project already has is refused, as in create; --allow-duplicate renames
it anyway.`,
		Example: `  chainstack projects update PR-123-456-789 --name production
  chainstack projects update PR-123-456-789 --description ""`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runProjectsUpdate(cmd, args[0], opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.name, "name", "", "the new name (default: unchanged)")
	flags.StringVar(&opts.description, "description", "", "the new description (default: unchanged)")
	flags.BoolVar(&opts.allowDuplicate, "allow-duplicate", false,
		"rename it even if another project has this name (default: refuse)")
	addDryRunFlag(cmd, &opts.writeOptions)
	return cmd
}

func (a *app) newProjectsDeleteCmd() *cobra.Command {
	opts := &writeOptions{}
	cmd := &cobra.Command{
		Use:     "delete <project-id>",
		Aliases: []string{"rm"},
		Short:   "Delete a project",
		Long: `delete removes an empty project. A project with nodes in it can't be deleted:
it exits 1, code protected, naming the nodes to delete first.

It asks for confirmation in a terminal; elsewhere it needs --yes. --dry-run
checks that the project exists and is empty, and prints the request.`,
		Example: `  chainstack projects delete PR-123-456-789
  chainstack projects rm PR-123-456-789 --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runProjectsDelete(cmd, args[0], opts)
		},
	}
	addDryRunFlag(cmd, opts)
	addYesFlag(cmd, opts)
	return cmd
}

func (a *app) runProjectsCreate(cmd *cobra.Command, opts *projectsCreateOptions) error {
	opts.name = strings.TrimSpace(opts.name) // as the API stores it
	if opts.name == "" {
		return chainstack.Invalid("--name is required", "Pass --name with the project's name.")
	}
	if err := checkName("project", opts.name); err != nil {
		return err
	}
	if err := a.checkWriteFields(projectFields...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	body := cloudapi.ProjectChanges{Name: &opts.name}
	if cmd.Flags().Changed("description") {
		body.Description = &opts.description
	}

	// The projects already named so: worth a warning, and not the one a
	// timed-out create made.
	before, err := a.projectsNamed(cmd, client, opts.name)
	if err != nil {
		return apiError(err, current)
	}
	var duplicate check
	existing := ""
	switch {
	case len(before) == 0:
		duplicate = passed("duplicate", fmt.Sprintf("no project is named %q", opts.name))
	case opts.allowDuplicate:
		duplicate = info("duplicate", sameName(before, opts.name)+"; --allow-duplicate creates another")
	case opts.reuseExisting && len(before) == 1:
		existing = before[0]
		duplicate = info("duplicate", fmt.Sprintf("%s is already named %q: --reuse-existing returns it, and nothing is sent", before[0], opts.name))
	case opts.reuseExisting:
		duplicate = failed("duplicate", &chainstack.Error{
			Code: chainstack.CodeDuplicate,
			Message: fmt.Sprintf("%d projects are named %q: %s; --reuse-existing needs exactly one",
				len(before), opts.name, strings.Join(before, ", ")),
			Hint:       "Check them with `chainstack projects get <id>`, or use another name.",
			ResourceID: before[0],
			Exit:       chainstack.ExitInvalid,
		})
	default:
		duplicate = failed("duplicate", &chainstack.Error{
			Code:    chainstack.CodeDuplicate,
			Message: fmt.Sprintf("a project is already named %q: %s", opts.name, before[0]),
			Hint: "Pass --reuse-existing to get the existing project from this command, pick another name, " +
				"or pass --allow-duplicate to create a second one.",
			ResourceID: before[0],
			Exit:       chainstack.ExitInvalid,
		})
	}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPost, "/v2/projects/", body, []check{duplicate})
	}
	if duplicate.err != nil {
		return duplicate.err
	}
	if existing != "" {
		a.printer().Warning("Project %s is already named %q, so it's returned and nothing was created (--reuse-existing).",
			existing, opts.name)
		return a.returnProject(cmd, client, current, existing, false)
	}
	if len(before) > 0 {
		a.printer().Warning("%s; creating another (--allow-duplicate).", sameName(before, opts.name))
	}

	project, err := client.CreateProjectRaw(cmd.Context(), body)
	if err = sentOrUnreadable(project, err); err != nil {
		return a.unconfirmedProjectCreate(cmd, client, current, err, opts, before)
	}
	id := idOf(project)
	a.printer().Success("Created project %s.", id)
	if err := a.printWritten(project, projectColumns); err != nil {
		return madeButNotShown(err, "the project was created as "+id, id, "chainstack projects get "+shellQuote(id))
	}
	return nil
}

// projectRenameCheck checks that no other project has the new name, unless
// --allow-duplicate.
func (a *app) projectRenameCheck(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string,
	opts *projectsUpdateOptions,
) (check, error) {
	if opts.allowDuplicate {
		return info("duplicate", "skipped: --allow-duplicate"), nil
	}
	named, err := a.projectsNamed(cmd, client, opts.name)
	if err != nil {
		return check{}, apiError(err, current)
	}
	others := slices.DeleteFunc(named, func(other string) bool { return strings.EqualFold(other, id) })
	if len(others) == 0 {
		return passed("duplicate", fmt.Sprintf("no other project is named %q", opts.name)), nil
	}
	return failed("duplicate", &chainstack.Error{
		Code:       chainstack.CodeDuplicate,
		Message:    fmt.Sprintf("another project is already named %q: %s", opts.name, others[0]),
		Hint:       "Pick another name, or pass --allow-duplicate to give two projects the same name.",
		ResourceID: others[0],
		Exit:       chainstack.ExitInvalid,
	}), nil
}

// returnProject is create's result when --reuse-existing found the project:
// the project as the API has it. unconfirmed says it appeared after a create
// the API didn't confirm.
func (a *app) returnProject(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string,
	unconfirmed bool,
) error {
	project, err := client.GetProjectRaw(cmd.Context(), id)
	if err != nil {
		if cmd.Context().Err() != nil {
			return interruptedReturning("project", id, unconfirmed)
		}
		e := apiError(err, current)
		e.ResourceID = id
		return e
	}
	return a.printWritten(project, projectColumns)
}

func (a *app) runProjectsUpdate(cmd *cobra.Command, id string, opts *projectsUpdateOptions) error {
	if err := cleanID("project", "chainstack projects list", &id); err != nil {
		return err
	}
	body := cloudapi.ProjectChanges{}
	if cmd.Flags().Changed("name") {
		opts.name = strings.TrimSpace(opts.name) // as the API stores it
		if opts.name == "" {
			return chainstack.Invalid("--name can't be empty", "Pass the new name, or leave --name out.")
		}
		if err := checkName("project", opts.name); err != nil {
			return err
		}
		body.Name = &opts.name
	}
	if cmd.Flags().Changed("description") {
		body.Description = &opts.description
	}
	if body.Name == nil && body.Description == nil {
		return chainstack.Invalid("nothing to change", "Pass --name, --description, or both.")
	}
	if err := a.checkWriteFields(projectFields...); err != nil {
		return err
	}
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	client := a.client(current.APIURL, current.APIKey)
	var checks []check
	if opts.dryRun || body.Name != nil {
		// A rename checks the project exists first, so a missing project
		// reads as not found, not as a name clash.
		exists, checkErr := a.projectExists(cmd, client, current, &id)
		if checkErr != nil {
			return checkErr
		}
		checks = append(checks, exists)
	}
	if body.Name != nil && firstFailure(checks) == nil {
		clash, clashErr := a.projectRenameCheck(cmd, client, current, id, opts)
		if clashErr != nil {
			return clashErr
		}
		checks = append(checks, clash)
	}
	if opts.dryRun {
		return a.printDryRun(cmd, current, http.MethodPatch, "/v2/projects/"+url.PathEscape(id)+"/", body, checks)
	}
	if failure := firstFailure(checks); failure != nil {
		return failure
	}
	project, err := client.UpdateProjectRaw(cmd.Context(), id, body)
	if err = sentOrUnreadable(project, err); err != nil {
		e := writeError(err, current, id, "chainstack projects get "+shellQuote(id))
		if e.Status == http.StatusNotFound {
			e = notFound(e, "project "+id, projectsListHint)
		}
		return e
	}
	a.printer().Success("Updated project %s.", id)
	if err := a.printWritten(project, projectColumns); err != nil {
		return madeButNotShown(err, "the project was updated", id, "chainstack projects get "+shellQuote(id))
	}
	return nil
}

func (a *app) runProjectsDelete(cmd *cobra.Command, id string, opts *writeOptions) error {
	if err := cleanID("project", "chainstack projects list", &id); err != nil {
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
		exists, existsErr := a.projectExists(cmd, client, current, &id)
		if existsErr != nil {
			return existsErr
		}
		checks := []check{exists}
		if exists.err == nil {
			empty, emptyErr := a.projectEmpty(cmd, client, current, id)
			if emptyErr != nil {
				return emptyErr
			}
			checks = append(checks, empty)
		}
		return a.printDryRun(cmd, current, http.MethodDelete, "/v2/projects/"+url.PathEscape(id)+"/", nil, checks)
	}
	project, err := client.GetProjectRaw(cmd.Context(), id)
	if err != nil {
		e := apiError(err, current)
		if e.Status == http.StatusNotFound {
			e = notFound(e, "project "+id, projectsListHint)
		}
		return e
	}
	id = cmp.Or(idOf(project), id) // as the API has it, as projectExists does
	name := nameOf(project)
	if !opts.yes && a.io.InTTY && a.io.ErrTTY {
		// About to ask a person: refuse a project with nodes first, rather than
		// after a yes. Without a prompt the API's refusal is enough, and reading
		// every node costs time in a large organization.
		empty, emptyErr := a.projectEmpty(cmd, client, current, id)
		if emptyErr != nil {
			return emptyErr
		}
		if empty.err != nil {
			return empty.err
		}
	}
	if err := a.confirm(cmd.Context(), fmt.Sprintf("Delete project %s (%q)?", id, name), opts.yes); err != nil {
		return err
	}
	if err := client.DeleteProject(cmd.Context(), id); err != nil {
		e := writeError(err, current, id, "chainstack projects get "+shellQuote(id))
		if e.Code == chainstack.CodeProtected {
			if nodes, listErr := a.projectNodes(cmd, client, id); listErr == nil && len(nodes) > 0 {
				e.Message = "the project still has nodes: " + describeNodes(nodes)
				e.Hint = "Delete them with `chainstack nodes delete <node-id>`, then delete the project again."
			}
		}
		return e
	}
	a.printer().Success("Deleted project %s.", id)
	if err := a.printDeleted("Project", "project", id); err != nil {
		return madeButNotShown(err, "the project was deleted", id, "chainstack projects get "+shellQuote(id))
	}
	return nil
}

// sameName says which projects already have a name: the first, and how many
// more.
func sameName(ids []string, name string) string {
	text := fmt.Sprintf("%s is already named %q", ids[0], name)
	if len(ids) > 1 {
		text = fmt.Sprintf("%s and %d more are already named %q", ids[0], len(ids)-1, name)
	}
	return text
}

// projectsNamed returns the ids of the projects named exactly name, oldest
// first. The API's name filter matches part of a name; the CLI compares the
// whole name.
func (a *app) projectsNamed(cmd *cobra.Command, client *cloudapi.Client, name string) ([]string, error) {
	list, err := client.ListProjectsRaw(cmd.Context(), cloudapi.ProjectFilter{Name: name}, 0)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, raw := range list.Items {
		if nameOf(raw) == name {
			ids = append(ids, idOf(raw))
		}
	}
	return ids, nil
}

// unconfirmedProjectCreate is create's error when the API didn't confirm the
// create: it looks for the project, as nodes create does for a node, and says
// what it found and what to do next.
func (a *app) unconfirmedProjectCreate(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context,
	err error, opts *projectsCreateOptions, before []string,
) error {
	check := "chainstack projects list --name " + shellQuote(opts.name)
	e := writeError(err, current, "", check)
	if e.Outcome != chainstack.OutcomeUnknown {
		return e
	}
	if cmd.Context().Err() != nil { // after Ctrl-C, no time to look
		return interruptedBeforeLooking(e, err, check)
	}
	a.printer().Warning("The API didn't confirm the create. Looking for a project named %q for up to %s.",
		opts.name, durationText(createSettleTimeout))
	ids, looked := a.projectAppeared(cmd, client, opts.name, before)
	found := ""
	if len(ids) == 1 {
		found = ids[0]
	}
	switch {
	case cmd.Context().Err() != nil:
		// Ctrl-C ended the search early, so it says nothing about the project.
		return interruptedSearch(e, err, "project", check, ids)
	case found != "" && opts.reuseExisting:
		// The caller made the name the project's identity: --reuse-existing
		// gets here only when no project had the name before.
		a.printer().Warning("Project %s named %q appeared after the create was sent; returning it (--reuse-existing).",
			found, opts.name)
		return a.returnProject(cmd, client, current, found, true)
	case found != "":
		// It may be another caller's with the same name, so it's named for the
		// caller to check, never reported as created.
		e.ResourceID = found
		e.Message += fmt.Sprintf("; a project named %q appeared after it: %s, probably this one", opts.name, found)
		e.Hint = "Run `chainstack projects get " + shellQuote(found) + "` to check it, or run the same create with " +
			"--reuse-existing to use it. Don't run create again without one of them."
		if opts.allowDuplicate { // --reuse-existing would find the project that had the name before
			e.Hint = "Run `chainstack projects get " + shellQuote(found) + "` to check it. Don't run create again."
		}
	case len(ids) > 1:
		e.Message += fmt.Sprintf("; %d projects named %q appeared after it: %s, so which is this one isn't known",
			len(ids), opts.name, strings.Join(ids, ", "))
		e.Hint = "Run `" + check + "` to check them. Don't run create again."
	case !looked && accepted(err): // the API said yes: keep its "don't run this again"
		e.Message += "; looking for the project failed too"
	case !looked:
		e.Message += "; looking for the project failed too, so whether it was made isn't known"
		e.Hint = waitThenCheck(check)
	case accepted(err):
		// The API said yes: a create run again now would make a second project.
		e.Message += fmt.Sprintf("; no new project named %q has appeared yet, after %s",
			opts.name, durationText(createSettleTimeout))
		e.Hint = "Don't run the create again yet: run `" + check + "` in a few minutes to find the project."
	case opts.allowDuplicate:
		// --reuse-existing would return the project that had the name before.
		e.Message += fmt.Sprintf("; no new project named %q appeared within %s, so it probably wasn't made",
			opts.name, durationText(createSettleTimeout))
		e.Hint = waitThenCheck(check)
	default:
		e.Message += fmt.Sprintf("; no project named %q appeared within %s, so it probably wasn't made",
			opts.name, durationText(createSettleTimeout))
		e.Hint = "Run the same create with --reuse-existing to try again safely: it returns the project if it appears after all."
	}
	return e
}

// projectAppeared is the id of the project a create that wasn't confirmed may
// have made: named name, and not one of the ids there before. The API can hold
// a create, so it looks again every createSettleInterval for
// createSettleTimeout. It returns the new ids as soon as a look finds any —
// one is the project, several can't be told apart — and whether the last look
// worked.
func (a *app) projectAppeared(cmd *cobra.Command, client *cloudapi.Client, name string, before []string) (ids []string, looked bool) {
	deadline := time.Now().Add(createSettleTimeout)
	for {
		list, err := client.ListProjectsRaw(cmd.Context(), cloudapi.ProjectFilter{Name: name}, 0)
		looked = err == nil
		if looked {
			ids = nil
			for _, raw := range list.Items {
				if id := idOf(raw); id != "" && nameOf(raw) == name && !slices.Contains(before, id) {
					ids = append(ids, id)
				}
			}
			if len(ids) > 0 {
				return ids, true
			}
		}
		if !time.Now().Before(deadline) || sleepCtx(cmd.Context(), createSettleInterval) != nil {
			return ids, looked
		}
	}
}

// projectExists checks that a project exists, and sets id to the project's id
// as the API has it: the API takes an id in any case, but a node's project is
// the id as it has it.
func (a *app) projectExists(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id *string) (check, error) {
	project, err := client.GetProjectRaw(cmd.Context(), *id)
	if err == nil {
		*id = cmp.Or(idOf(project), *id)
		return passed("project_exists", fmt.Sprintf("%s is %q", *id, nameOf(project))), nil
	}
	e := apiError(err, current)
	if e.Status != http.StatusNotFound {
		return check{}, e
	}
	return failed("project_exists", notFound(e, "project "+*id, projectsListHint)), nil
}

func (a *app) projectEmpty(cmd *cobra.Command, client *cloudapi.Client, current chainstack.Context, id string) (check, error) {
	nodes, err := a.projectNodes(cmd, client, id)
	if err != nil {
		return check{}, apiError(err, current)
	}
	if len(nodes) == 0 {
		return passed("project_empty", "the project has no nodes"), nil
	}
	return failed("project_empty", &chainstack.Error{
		Code: chainstack.CodeProtected, Message: "the project still has nodes: " + describeNodes(nodes),
		Hint: "Delete them with `chainstack nodes delete <node-id>`, then delete the project.", ResourceID: id,
		Exit: chainstack.ExitInvalid,
	}), nil
}

// projectNodes returns a project's nodes from v2, matching the id in any case,
// as the API does.
func (a *app) projectNodes(cmd *cobra.Command, client *cloudapi.Client, id string) ([]json.RawMessage, error) {
	ctx, done := a.listProgress(cmd.Context(), "nodes")
	list, err := client.ListNodesRaw(ctx)
	done()
	if err != nil {
		return nil, err
	}
	var nodes []json.RawMessage
	for _, raw := range list.Items {
		var n struct {
			Project string `json:"project"`
		}
		if json.Unmarshal(raw, &n) == nil && strings.EqualFold(n.Project, id) {
			nodes = append(nodes, raw)
		}
	}
	return nodes, nil
}

// describeNodes names up to five nodes, then how many more.
func describeNodes(nodes []json.RawMessage) string {
	parts := make([]string, 0, 5)
	for _, raw := range nodes[:min(len(nodes), 5)] {
		parts = append(parts, fmt.Sprintf("%s (%q)", idOf(raw), nameOf(raw)))
	}
	text := strings.Join(parts, ", ")
	if len(nodes) > 5 {
		text += fmt.Sprintf(" and %d more", len(nodes)-5)
	}
	return text
}

// nameOf is a resource's name, or "" when it has none.
func nameOf(raw json.RawMessage) string {
	var r struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	return r.Name
}
