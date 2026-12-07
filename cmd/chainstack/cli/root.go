// Package cli is the chainstack command tree. The output, error and config
// contract it follows lives in internal/chainstack.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
	"github.com/chainstack/cli/internal/version"
)

// product is the binary's name and its User-Agent product token.
const product = "chainstack"

// maxRetryWait is the longest Retry-After a rate-limited read waits out before
// its one retry.
const maxRetryWait = 30 * time.Second

// IO is what one run reads and writes. main uses the process's; tests build
// their own.
type IO struct {
	In         io.Reader
	Out        io.Writer
	Err        io.Writer
	Getenv     func(key string) string
	ReadSecret func() (string, error) // reads a line from the terminal without echo
	// RestoreTerminal puts the terminal back as ReadSecret found it, when Ctrl-C
	// abandons the read with echo still off. nil in tests.
	RestoreTerminal func()
	Transport       http.RoundTripper // nil: Go's default; tests inject one
	InTTY           bool
	OutTTY          bool
	ErrTTY          bool
}

// ProcessIO is the running process's stdin, stdout, stderr and environment.
func ProcessIO() IO {
	var saved atomic.Pointer[term.State]
	return IO{
		In:     os.Stdin,
		Out:    os.Stdout,
		Err:    os.Stderr,
		Getenv: os.Getenv,
		ReadSecret: func() (string, error) {
			if state, err := term.GetState(int(os.Stdin.Fd())); err == nil {
				saved.Store(state)
			}
			secret, err := term.ReadPassword(int(os.Stdin.Fd()))
			return string(secret), err
		},
		RestoreTerminal: func() {
			if state := saved.Load(); state != nil {
				if err := term.Restore(int(os.Stdin.Fd()), state); err != nil {
					return // the process is about to exit: nothing more to try
				}
			}
		},
		InTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		OutTTY: term.IsTerminal(int(os.Stdout.Fd())),
		ErrTTY: term.IsTerminal(int(os.Stderr.Fd())),
	}
}

// Run executes one command line and returns its exit code. Every failure is
// printed once, here.
func Run(args []string, stdio IO) int {
	return RunContext(context.Background(), args, stdio)
}

// RunContext is Run, stopped when ctx is cancelled, as main does on Ctrl-C:
// the command then says what it knows — above all, whether a write it sent
// may have been made — and the exit code is ExitInterrupted.
func RunContext(ctx context.Context, args []string, stdio IO) int {
	keys := &secrets{}
	keys.add(stdio.Getenv(chainstack.EnvAPIKey))
	stdio.Out = redactingWriter{w: stdio.Out, s: keys}
	stdio.Err = redactingWriter{w: stdio.Err, s: keys}
	a := &app{io: stdio, secrets: keys}
	root := a.newRootCmd() //nolint:contextcheck // ctx reaches each command through ExecuteContextC, as cmd.Context()
	root.SetArgs(args)
	root.SetIn(stdio.In)
	root.SetOut(stdio.Out)
	root.SetErr(stdio.Err)

	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return chainstack.ExitOK
	}
	if a.out == nil && a.outputFlag == "" && !a.jsonFlag {
		// Failed before flags finished parsing — still honour an explicit -o or --json.
		a.outputFlag = outputFromArgs(args)
	}
	e := chainstack.AsError(err)
	if ctx.Err() != nil {
		e = interrupted(e)
	}
	if e.Code == chainstack.CodeInvalid && e.Status == 0 && e.Hint == "" {
		e.Hint = fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath())
	}
	a.printer().Error(e)
	return e.Exit
}

// interrupted is the error of a run Ctrl-C stopped. An error that says
// something specific stays as the command reported it, its code and exit
// included: a write that may have been made, or a resource it made but
// couldn't show. The command marks what Ctrl-C itself cut short as
// interrupted; anything else is just "interrupted".
func interrupted(e *chainstack.Error) *chainstack.Error {
	switch {
	case e.Code == chainstack.CodeInterrupted:
		e.Exit = chainstack.ExitInterrupted
		return e
	case e.Outcome != "" || e.ResourceID != "":
		return e
	}
	return &chainstack.Error{Code: chainstack.CodeInterrupted, Message: "interrupted", Exit: chainstack.ExitInterrupted}
}

// NewRootCmd builds the command tree for one run — for tests and generated
// docs; Run is the entry point.
func NewRootCmd(stdio IO) *cobra.Command {
	return (&app{io: stdio}).newRootCmd()
}

// app holds one run's global flags and the Printer they configure.
type app struct {
	io          IO
	secrets     *secrets // replaced by (redacted) in all output
	out         *chainstack.Printer
	outputFlag  string
	jsonFlag    bool
	contextFlag string
	fields      []string
	noColor     bool
	verbose     bool
	// command is the running command's name for the User-Agent, set in
	// setup; invocationID is the run's id, made on first use.
	command      string
	invocationID string
}

func (a *app) newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   product,
		Short: "Work with the Chainstack Platform from the command line",
		Long: `chainstack is the command-line interface for the Chainstack Platform. It
talks to the Platform API with an API key from the Chainstack console.

Results go to stdout: a table in a terminal, for people; JSON otherwise, for
scripts and agents. -o picks a format; --json is short for -o json, and gets
JSON even in a terminal; -o markdown is for an agent to put in a reply where
markdown renders. It uses field names, as JSON does: as column headers in a
list, as row labels for one resource. Messages and errors go to stderr. With
JSON or YAML output, stderr is JSON lines: each line is one {"warning"},
{"request"} (--verbose) or {"error"} object. The exceptions are prompts — the
key prompt of 'auth login', and the confirmation of a delete or a deactivation
— which appear only when stdin and stderr are both a terminal, and a long
list's progress, which shows only when stderr is a terminal and is erased once
the list is read.

The API key comes from 'chainstack auth login', or CHAINSTACK_API_KEY, which
wins. CHAINSTACK_API_URL overrides the API URL, https://api.chainstack.com, for
a run, with a warning naming the host; plain http:// to another machine is
refused unless CHAINSTACK_ALLOW_HTTP=1. CHAINSTACK_OUTPUT overrides the output
format.

In JSON and YAML a list is {"schema", "items", "has_more"}, not an array: the
rows are in items, as in chainstack nodes list --json | jq '.items[].id'. Every
list returns all rows; with --limit, that many, reading only as far as it needs.
A read the API rate-limits (HTTP 429) is retried once when the API asks for a
wait of 30 seconds or less.

Exit codes: 0 success; 1 fix the command or its input; 2 a transient or server
error: safe to retry for reads, and for a write the error says whether it may
have been made ("outcome": "unknown") and what to check first; 4 a missing or
rejected API key; 130 interrupted by Ctrl-C, which also says whether a write
may have been made (a shell shows 143 after a SIGTERM). A second Ctrl-C quits
at once.`,
		Example: `  # Store an API key, then check it
  chainstack auth login
  chainstack auth status

  # List projects, and read them as JSON
  chainstack projects list
  chainstack projects list -o json --fields id,name

  # Create a node; with --reuse-existing, running it again returns the same node
  chainstack nodes create --name my-node --project PR-123-456-789 --network ethereum-sepolia-testnet --wait --reuse-existing`,
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		PersistentPreRunE: a.setup,
		Args:              cobra.ArbitraryArgs,
		RunE:              groupRunE,
	}

	flags := root.PersistentFlags()
	flags.StringVarP(&a.outputFlag, "output", "o", "",
		"output format: table, json, yaml or markdown; markdown is for an agent to put in a reply where markdown renders, and in a terminal the table is the one to read (default: CHAINSTACK_OUTPUT, then table in a terminal and json otherwise)")
	flags.BoolVar(&a.jsonFlag, "json", false, "short for -o json (default: off)")
	flags.StringSliceVar(&a.fields, "fields", nil,
		"show only these fields, comma-separated, in every format (default: all fields)")
	flags.StringVar(&a.contextFlag, "context", "",
		`context to use; only "cloud" for now (default: CHAINSTACK_CONTEXT, then the config file's current context, then cloud)`)
	flags.BoolVar(&a.noColor, "no-color", false,
		"no colored messages; NO_COLOR does the same (default: color only when stderr is a terminal)")
	flags.BoolVar(&a.verbose, "verbose", false,
		"print one stderr line per API request: method, path, status and duration (default: off)")
	// --version is the root's only: `chainstack version` has the build details.
	root.Version = strings.TrimPrefix(version.Version, "v")
	root.SetVersionTemplate("chainstack {{.Version}}\n")
	root.Flags().Bool("version", false, "print the version and exit; 'chainstack version' adds the build details (default: off)")
	if err := root.RegisterFlagCompletionFunc("output", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return chainstack.Formats, cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic("register output flag completion: " + err.Error())
	}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return chainstack.Invalid(flagErrorMessage(err), flagHint(cmd, err))
	})

	root.AddCommand(a.newAuthCmd(), a.newNodesCmd(), a.newProjectsCmd(), a.newDeploymentOptionsCmd(), a.newAccessRulesCmd(),
		a.newVersionCmd(), a.newCompletionCmd())
	return root
}

// setup applies the global flags before any command runs.
func (a *app) setup(cmd *cobra.Command, _ []string) error {
	a.command = commandName(cmd)
	format, err := chainstack.ResolveFormat(a.output(), a.io.Getenv(chainstack.EnvOutput), a.io.OutTTY)
	a.out = a.newPrinter(format)
	if conflict := a.outputConflict(); conflict != nil {
		return conflict
	}
	return err
}

// output is the format -o and --json ask for: json with --json.
func (a *app) output() string {
	if a.jsonFlag {
		return string(chainstack.FormatJSON)
	}
	return a.outputFlag
}

// outputConflict fails when --json and -o name different formats.
func (a *app) outputConflict() error {
	if a.jsonFlag && a.outputFlag != "" && !strings.EqualFold(strings.TrimSpace(a.outputFlag), string(chainstack.FormatJSON)) {
		return chainstack.Invalid("--json and -o ask for different formats", "Pass one of them.")
	}
	return nil
}

// printer is the run's Printer. A run that failed before setup — a bad flag,
// an unknown command — gets one from whatever the flags parsed so far.
func (a *app) printer() *chainstack.Printer {
	if a.out == nil {
		format, err := chainstack.ResolveFormat(a.output(), a.io.Getenv(chainstack.EnvOutput), a.io.OutTTY)
		if err != nil {
			format = chainstack.DefaultFormat(a.io.OutTTY)
		}
		a.out = a.newPrinter(format)
	}
	return a.out
}

func (a *app) newPrinter(format chainstack.Format) *chainstack.Printer {
	color := !a.noColor && a.io.Getenv("NO_COLOR") == "" && a.io.ErrTTY
	p := chainstack.NewPrinter(a.io.Out, a.io.Err, format, color)
	p.Fields = cleanFields(a.fields)
	p.Indent = a.io.OutTTY
	p.Notices = a.io.ErrTTY
	p.ProgressLine = a.io.ErrTTY && a.io.Getenv("TERM") != "dumb"
	p.Verbose = a.verbose
	return p
}

// currentContext loads the config file and resolves the context to use.
func (a *app) currentContext() (*chainstack.Config, chainstack.Context, error) {
	path, err := chainstack.ConfigPath(a.io.Getenv)
	if err != nil {
		return nil, chainstack.Context{}, err
	}
	cfg, err := chainstack.LoadConfig(path)
	if err != nil {
		return nil, chainstack.Context{}, err
	}
	current, err := cfg.Context(a.contextFlag, a.io.Getenv)
	a.secrets.add(current.APIKey)
	a.secrets.add(current.IgnoredStoredKey)
	return cfg, current, err
}

// apiContext is the context for a command that calls the API: it needs a key
// and a usable URL.
func (a *app) apiContext() (chainstack.Context, error) {
	_, current, err := a.currentContext()
	if err != nil {
		return chainstack.Context{}, err
	}
	if current.APIKey == "" {
		return chainstack.Context{}, chainstack.NotLoggedIn()
	}
	if !plausibleKey(current.APIKey) {
		if current.KeySource == chainstack.KeySourceEnv {
			return chainstack.Context{}, badKey("CHAINSTACK_API_KEY",
				"Set it to the key from the Chainstack console, or unset it to use the stored key.")
		}
		return chainstack.Context{}, badKey("the stored API key", "Run `chainstack auth login` to store the key again.")
	}
	if err := checkAPIURL(current.APIURL); err != nil {
		return chainstack.Context{}, err
	}
	if err := a.checkKeyDestination(current.APIURL); err != nil {
		return chainstack.Context{}, err
	}
	a.warnIfKeyOverridden(current)
	return current, nil
}

// warnIfKeyOverridden warns when CHAINSTACK_API_KEY is used instead of a
// different stored key: the two can belong to different organizations, and a
// key exported in a shell profile is easy to forget.
func (a *app) warnIfKeyOverridden(current chainstack.Context) {
	if current.IgnoredStoredKey == "" {
		return
	}
	a.printer().Warning("Using CHAINSTACK_API_KEY (key %s), not the stored key (%s) for context %q. "+
		"Unset CHAINSTACK_API_KEY to use the stored key, or run `chainstack auth logout` to remove it.",
		keyLabel(current.APIKey), keyLabel(current.IgnoredStoredKey), current.Name)
}

// keyLabel names a key by its public prefix, never its secret. A value that
// isn't a key isn't shown at all: it may be another kind of secret.
func keyLabel(key string) string {
	if !plausibleKey(key) {
		return "that isn't an API key"
	}
	if p := cloudapi.KeyPrefix(key); p != "" {
		return p + "…"
	}
	return "without a prefix"
}

func (a *app) client(apiURL, apiKey string) *cloudapi.Client {
	opts := []cloudapi.Option{
		cloudapi.WithProduct(product),
		cloudapi.WithCaller(a.command, detectAgent(a.io.Getenv), a.invocation()),
		cloudapi.WithRequestLog(a.printer().Request),
		cloudapi.WithReadRetry(maxRetryWait, func(wait time.Duration) {
			a.printer().Warning("The Chainstack API is limiting requests (HTTP 429); retrying once in %ds.", int(wait.Seconds()))
		}),
	}
	if a.io.Transport != nil {
		opts = append(opts, cloudapi.WithTransport(a.io.Transport))
	}
	return cloudapi.NewClient(apiURL, apiKey, opts...)
}

// envAllowHTTP lets the API key go over plain http:// to another machine.
const envAllowHTTP = "CHAINSTACK_ALLOW_HTTP"

// checkKeyDestination runs before the API key is sent anywhere. Anything that
// can set one environment variable — a project's .envrc, a CI variable — can
// point CHAINSTACK_API_URL elsewhere, so plain http:// to another machine is
// refused unless CHAINSTACK_ALLOW_HTTP opts in, and any API URL but the
// default one is named in a warning. This machine is exempt — local
// development and test listeners run there — as exactly Go's proxy rules
// exempt it: the host localhost, in lower case, or a loopback IP. Any other
// spelling, such as LOCALHOST or localhost., can go through HTTP_PROXY.
func (a *app) checkKeyDestination(apiURL string) error {
	u, err := url.Parse(apiURL)
	if err != nil {
		return checkAPIURL(apiURL)
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	if u.Scheme == "http" {
		if !envOn(a.io.Getenv(envAllowHTTP)) {
			return chainstack.Invalid(fmt.Sprintf("CHAINSTACK_API_URL is plain http:// to %s, so the API key would cross the "+
				"network unencrypted; nothing was sent", u.Host),
				"Use https://, or set "+envAllowHTTP+"=1 if you mean to send it unencrypted.")
		}
		a.printer().Warning("Sending the API key over plain HTTP to %s (%s is set)", u.Host, envAllowHTTP)
		return nil
	}
	def, err := url.Parse(chainstack.DefaultAPIURL)
	sameHost := err == nil && strings.EqualFold(host, def.Hostname()) && (u.Port() == "" || u.Port() == "443")
	if !sameHost && def != nil {
		a.printer().Warning("Sending the API key to %s, not %s: CHAINSTACK_API_URL is set.", u.Host, def.Host)
	}
	return nil
}

// envOn reports whether an opt-in environment variable is on: 1 or true, as
// strconv.ParseBool reads them.
func envOn(value string) bool {
	on, err := strconv.ParseBool(strings.TrimSpace(value))
	return err == nil && on
}

// groupRunE is the RunE of a command group: help with no arguments, an
// error for an unknown subcommand rather than help and exit 0.
func groupRunE(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return unknownCommand(cmd, args[0])
	}
	return cmd.Help()
}

// flagWord is what a mistyped long flag looks like, after its dashes.
var flagWord = regexp.MustCompile(`^[a-z][a-z-]{0,29}$`)

// commandWord is what a mistyped command looks like. Anything else, such as
// an API key typed in the wrong place, isn't repeated in the error, which can
// end up in a CI log.
var commandWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

// unknownCommand is the error for a subcommand cmd doesn't have, suggesting
// the closest ones.
func unknownCommand(cmd *cobra.Command, name string) error {
	path := cmd.CommandPath()
	hint := fmt.Sprintf("Run `%s --help` for its commands.", path)
	if !commandWord.MatchString(name) {
		return chainstack.Invalid(fmt.Sprintf("`%s` has no such command (the argument isn't shown, in case it's a secret)", path), hint)
	}
	if suggestions := closestCommands(cmd, name); len(suggestions) > 0 {
		for i, s := range suggestions {
			suggestions[i] = fmt.Sprintf("`%s %s`", path, s)
		}
		hint = fmt.Sprintf("Did you mean %s? %s", strings.Join(suggestions, " or "), hint)
	}
	return chainstack.Invalid(fmt.Sprintf("unknown command %q for %q", name, path), hint)
}

// closestCommands returns the subcommands of cmd nearest to name: the fewest
// edits away, by name or alias, at most 2; a name that starts with what was
// typed counts as 1 edit away.
func closestCommands(cmd *cobra.Command, name string) []string {
	const farthest = 2
	name = strings.ToLower(name)
	best, closest := farthest+1, []string(nil)
	for _, sub := range cmd.Commands() {
		if !sub.IsAvailableCommand() {
			continue
		}
		distance := farthest + 1
		for _, n := range append([]string{sub.Name()}, sub.Aliases...) {
			n = strings.ToLower(n)
			d := editDistance(name, n)
			if strings.HasPrefix(n, name) {
				d = min(d, 1)
			}
			distance = min(distance, d)
		}
		switch {
		case distance > farthest:
		case distance < best:
			best, closest = distance, append(closest[:0], sub.Name())
		case distance == best:
			closest = append(closest, sub.Name())
		}
	}
	return closest
}

// flagErrorMessage words a flag-parsing error from flag names and types only.
// pflag's own messages repeat what was typed, and that can be an API key in
// the wrong place, as in auth login --api-key-stdin=<key>, which would then
// reach stderr, the JSON error line, CI logs and agent transcripts.
func flagErrorMessage(err error) string {
	var invalid *pflag.InvalidValueError
	var unknown *pflag.NotExistError
	var required *pflag.ValueRequiredError
	var syntax *pflag.InvalidSyntaxError
	switch {
	case errors.As(err, &invalid):
		name := invalid.GetFlag().Name
		switch invalid.GetFlag().Value.Type() {
		case "bool":
			return fmt.Sprintf("--%s takes no value", name)
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
			return fmt.Sprintf("--%s takes a whole number", name)
		case "duration":
			return fmt.Sprintf("--%s takes a duration, as in 30s or 10m", name)
		}
		return fmt.Sprintf("--%s can't take the value given", name)
	case errors.As(err, &unknown) && unknown.GetSpecifiedShortnames() != "":
		return "unknown flag: -" + unknown.GetSpecifiedName() // one letter, never more
	case errors.As(err, &unknown):
		// Named only when it looks like a flag, lowercase letters and dashes,
		// as every real flag is: an API key has a dot, and its secret part,
		// pasted alone, has capitals or digits. The hint names the real flag
		// it's closest to.
		if name := unknown.GetSpecifiedName(); flagWord.MatchString(name) {
			return "unknown flag: --" + name
		}
		return "unknown flag"
	case errors.As(err, &required) && required.GetSpecifiedShortnames() != "":
		return "flag needs a value: -" + required.GetSpecifiedName()
	case errors.As(err, &syntax):
		return "bad flag syntax"
	}
	return err.Error()
}

// flagHint is the fix for a flag error. An unknown flag that's an output
// format — --markdown, --yaml, --table — points to -o, as only JSON has a
// shorthand; one close to a real flag of the command names it; anything else
// points to the help.
func flagHint(cmd *cobra.Command, err error) string {
	help := fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath())
	name, ok := strings.CutPrefix(err.Error(), "unknown flag: --")
	if !ok {
		return help
	}
	name, _, _ = strings.Cut(name, "=")
	if slices.Contains(chainstack.Formats, strings.ToLower(name)) {
		return fmt.Sprintf("Pass -o %s; only JSON has a shorthand flag, --json.", strings.ToLower(name))
	}
	var flags []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			flags = append(flags, f.Name)
		}
	})
	near := closeNames(name, flags)
	if len(near) == 0 {
		return help
	}
	// Only the closest: a second, further guess is noise.
	best := editDistance(strings.ToLower(name), near[0])
	near = slices.DeleteFunc(near, func(n string) bool { return editDistance(strings.ToLower(name), n) > best })
	near = near[:min(len(near), 2)]
	for i := range near {
		near[i] = "--" + near[i]
	}
	return "Did you mean " + orList(near) + "?"
}

// closeNames returns up to 5 of names close to want, closest first: names
// that contain it or that it contains, then those a few edits away. Matching
// ignores case.
func closeNames(want string, names []string) []string {
	want = strings.ToLower(strings.TrimSpace(want))
	type scored struct {
		name  string
		score int
	}
	var found []scored
	seen := map[string]bool{}
	for _, name := range names {
		n := strings.ToLower(name)
		if seen[n] || n == "" {
			continue
		}
		seen[n] = true
		score := editDistance(want, n)
		if strings.Contains(n, want) || strings.Contains(want, n) {
			score = 0
		}
		if score <= 3 {
			found = append(found, scored{name, score})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score < found[j].score
		}
		return found[i].name < found[j].name
	})
	out := make([]string, 0, min(len(found), 5))
	for _, f := range found[:min(len(found), 5)] {
		out = append(out, f.name)
	}
	return out
}

// editDistance is the Levenshtein distance between a and b.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// noArgs rejects arguments for a command that takes none, without repeating
// them: one could be an API key typed in the wrong place, and the error can
// end up in a CI log.
func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	for _, arg := range args {
		// An output format is no secret: name it, and the fix.
		if format := strings.ToLower(strings.TrimLeft(arg, "-")); slices.Contains(chainstack.Formats, format) {
			return chainstack.Invalid(fmt.Sprintf("`%s` takes no arguments: %q is an output format", cmd.CommandPath(), format),
				fmt.Sprintf("Pass -o %s.", format))
		}
	}
	return chainstack.Invalid(fmt.Sprintf("`%s` takes no arguments (got %d, not shown in case one is a secret)", cmd.CommandPath(), len(args)),
		fmt.Sprintf("Run `%s --help` for usage.", cmd.CommandPath()))
}

// outputFromArgs finds -o/--output and --json in raw arguments, for errors
// raised before cobra parsed them. As in parsing, the last -o and the last
// --json win, and --json wins over -o, as output does; the conflict between
// them is reported only once the flags parse.
func outputFromArgs(args []string) string {
	output, asJSON := "", false
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		switch arg := args[i]; {
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "--json="):
			if value, err := strconv.ParseBool(strings.TrimPrefix(arg, "--json=")); err == nil {
				asJSON = value
			}
		case (arg == "-o" || arg == "--output") && i+1 < len(args):
			i++
			output = args[i]
		case strings.HasPrefix(arg, "--output="):
			output = strings.TrimPrefix(arg, "--output=")
		case strings.HasPrefix(arg, "-o") && len(arg) > 2 && !strings.HasPrefix(arg, "--"):
			output = strings.TrimPrefix(strings.TrimPrefix(arg, "-o"), "=")
		}
	}
	if asJSON {
		return string(chainstack.FormatJSON)
	}
	return output
}

func cleanFields(fields []string) []string {
	cleaned := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			cleaned = append(cleaned, f)
		}
	}
	return cleaned
}
