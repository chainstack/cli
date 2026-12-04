package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

const maxKeyBytes = 64 << 10

func (a *app) newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Store, check and remove the API key",
		Long: `auth manages the API key chainstack uses. The key is org-wide: create it in
the Chainstack console under Settings → API keys.

The key is stored in $XDG_CONFIG_HOME/chainstack/config.yaml, otherwise
~/.config/chainstack/config.yaml (mode 0600), and no command prints it.
CHAINSTACK_API_KEY overrides the stored key; when the two differ, every command
says which one it's using.`,
		Example: `  chainstack auth login
  chainstack auth status
  chainstack auth logout`,
		Args: cobra.ArbitraryArgs,
		RunE: groupRunE,
	}
	cmd.AddCommand(a.newLoginCmd(), a.newLogoutCmd(), a.newStatusCmd())
	return cmd
}

type loginOptions struct {
	apiKey      string
	apiKeyStdin bool
	noVerify    bool
}

func (a *app) newLoginCmd() *cobra.Command {
	opts := &loginOptions{}
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Check an API key and store it",
		Long: `login checks an API key with the Chainstack API and stores it for the current
context. A rejected key isn't stored.

The key comes from, in order: --api-key (unsafe: it ends up in shell history
and the process list), --api-key-stdin, a prompt when stdin and stderr are both
a terminal, or CHAINSTACK_API_KEY. In a terminal it prompts even when
CHAINSTACK_API_KEY is set, so an exported key that no longer works doesn't
stand in the way; with -o json or yaml it uses the variable, since stderr is
JSON lines then.

Returns the fields 'chainstack auth status' shows, for the key it stored:
key_source is always "file". If CHAINSTACK_API_KEY is set, later commands use
that instead, and auth status reports "env".`,
		Example: `  # Prompt for the key
  chainstack auth login

  # Pipe the key in
  printf %s "$KEY" | chainstack auth login --api-key-stdin`,
		Args: loginArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runLogin(cmd, opts)
		},
	}
	cmd.Flags().StringVar(&opts.apiKey, "api-key", "",
		"the API key (unsafe: it lands in shell history; prefer --api-key-stdin) (default: none)")
	cmd.Flags().BoolVar(&opts.apiKeyStdin, "api-key-stdin", false,
		"read the API key from stdin; refused when stdin is a terminal (default: off)")
	cmd.Flags().BoolVar(&opts.noVerify, "no-verify", false,
		"store the key without checking it with the API (default: off)")
	cmd.MarkFlagsMutuallyExclusive("api-key", "api-key-stdin")
	return cmd
}

// loginArgs refuses an API key passed as an argument, and doesn't repeat it.
func loginArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	return chainstack.Invalid("`chainstack auth login` takes no arguments (not shown, in case one is the API key)",
		"Pipe the key to `chainstack auth login --api-key-stdin`, or run `chainstack auth login` in a terminal to be prompted.")
}

func (a *app) newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Aliases: []string{"whoami"},
		Short:   "Check the API key and show its organization",
		Long: `status checks the API key with the Chainstack API on every run, and shows the
organization the key belongs to, the API URL, the key's public prefix, and
where the key came from: env (CHAINSTACK_API_KEY) or file (the config file).`,
		Example: `  chainstack auth status
  chainstack auth status -o json --fields organization`,
		Args: noArgs,
		RunE: a.runStatus,
	}
}

func (a *app) newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove the stored API key",
		Long: `logout deletes the stored API key for the current context, and succeeds even
when none is stored. Returns the context and whether a key was removed.

CHAINSTACK_API_KEY isn't affected: if it's set, commands keep using it.`,
		Example: `  chainstack auth logout`,
		Args:    noArgs,
		RunE:    a.runLogout,
	}
}

func (a *app) runLogin(cmd *cobra.Command, opts *loginOptions) error {
	cfg, current, err := a.currentContext()
	if err != nil {
		return err
	}
	apiURL := current.APIURL
	if urlErr := checkAPIURL(apiURL); urlErr != nil {
		return urlErr
	}
	key, fromEnv, err := a.loginKey(cmd.Context(), opts)
	if err != nil {
		return err
	}
	a.secrets.add(key)
	if !plausibleKey(key) {
		return badKey("the API key", "Copy the key from the Chainstack console again, then run `chainstack auth login` again.")
	}
	var org json.RawMessage
	if !opts.noVerify { // --no-verify sends nothing; commands that send the key check its destination
		if destErr := a.checkKeyDestination(apiURL); destErr != nil {
			return destErr
		}
		if org, err = a.verifyKey(cmd.Context(), apiURL, key, fromEnv); err != nil {
			return err
		}
	}
	obj, rows := statusResult(org, apiURL, key, chainstack.KeySourceFile)
	if err := a.printer().CheckFields(obj); err != nil {
		return err
	}

	if cmd.Context().Err() != nil { // Ctrl-C after the key arrived: store nothing
		return noKeyStored()
	}
	cfg.SetCloudKey(current.Name, key)
	if err := cfg.Save(); err != nil {
		return err
	}
	if envKey := strings.TrimSpace(a.io.Getenv(chainstack.EnvAPIKey)); envKey != "" && !plausibleKey(envKey) {
		a.printer().Warning("CHAINSTACK_API_KEY is set, but not to an API key, so commands refuse it instead of using "+
			"the key just stored (%s). Unset CHAINSTACK_API_KEY, and remove it from your shell profile.", keyLabel(key))
	} else if envKey != "" && envKey != key {
		a.printer().Warning("CHAINSTACK_API_KEY is set (key %s), so commands use it, not the key just stored (%s). "+
			"Unset CHAINSTACK_API_KEY, and remove it from your shell profile, to use the stored key.",
			keyLabel(envKey), keyLabel(key))
	}
	a.printer().Success("Stored the API key for context %q", current.Name)
	return a.printer().Resource(obj, rows)
}

// verifyKey checks a key before login stores it, and returns its organization.
func (a *app) verifyKey(ctx context.Context, apiURL, key string, fromEnv bool) (json.RawMessage, error) {
	org, err := a.client(apiURL, key).GetOrganizationV2(ctx)
	if err == nil {
		return org, nil
	}
	e := chainstack.FromAPI(err)
	if e.Exit == chainstack.ExitAuth {
		e.Message = "the API key was rejected, so it wasn't stored"
		e.Hint = "Check the key in the Chainstack console under Settings → API keys."
		if fromEnv {
			e.Message = "the API key in CHAINSTACK_API_KEY was rejected, so it wasn't stored"
			e.Hint = "Set CHAINSTACK_API_KEY to a valid key, or unset it, remove it from your shell profile, " +
				"and run `chainstack auth login` in a terminal to paste one."
		}
	} else {
		e.Message += "; the key wasn't stored"
	}
	return nil, e
}

// plausibleKey reports whether a key has only the characters an API key has:
// printable ASCII, no spaces. A space, a line break or a control character
// means something else was pasted, and HTTP can't carry it in a header
// anyway, so the request would fail as if the network were down.
func plausibleKey(key string) bool {
	for _, r := range key {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// badKey is the failure for a key plausibleKey refuses. It never shows the
// key: whatever was pasted may be a secret of another kind.
func badKey(which, hint string) *chainstack.Error {
	return &chainstack.Error{
		Code:    chainstack.CodeAuthenticationFailed,
		Message: which + " has spaces, line breaks or other characters an API key doesn't have, so it wasn't sent",
		Hint:    hint, Exit: chainstack.ExitAuth,
	}
}

// loginKey takes the key from --api-key, --api-key-stdin, a no-echo prompt or
// CHAINSTACK_API_KEY, in that order, and says whether it came from the
// environment. A person at a terminal gets the prompt even with the variable
// set: an exported key that was revoked would otherwise block login.
func (a *app) loginKey(ctx context.Context, opts *loginOptions) (key string, fromEnv bool, err error) {
	pipeHint := "Pipe it in with --api-key-stdin, or set CHAINSTACK_API_KEY."
	envKey := strings.TrimSpace(a.io.Getenv(chainstack.EnvAPIKey))
	switch {
	case strings.TrimSpace(opts.apiKey) != "":
		return strings.TrimSpace(opts.apiKey), false, nil
	case opts.apiKeyStdin:
		if a.io.InTTY {
			return "", false, chainstack.Invalid("--api-key-stdin reads the key from a pipe, but stdin is a terminal",
				"Pipe the key in, or run `chainstack auth login` without the flag to be prompted.")
		}
		raw, err := readAnswer(ctx, func() (string, error) {
			b, readErr := io.ReadAll(io.LimitReader(a.io.In, maxKeyBytes))
			return string(b), readErr
		})
		if errors.Is(err, context.Canceled) {
			return "", false, noKeyStored()
		}
		if err != nil {
			return "", false, chainstack.Invalid(fmt.Sprintf("can't read the API key from stdin: %v", err), pipeHint)
		}
		if key := strings.TrimSpace(raw); key != "" {
			return key, false, nil
		}
		return "", false, chainstack.Invalid("stdin was empty, so there's no API key to store", pipeHint)
	case a.io.InTTY && a.io.ErrTTY && a.io.ReadSecret != nil && (envKey == "" || !a.jsonStderr()):
		// Prompt only when a person is at the terminal: with stderr redirected, a
		// program may be reading it. With JSON or YAML output stderr is JSON lines,
		// so a set CHAINSTACK_API_KEY is used instead, as a script expects.
		if _, err := fmt.Fprint(a.io.Err, "Chainstack API key: "); err != nil {
			return "", false, fmt.Errorf("prompt for the API key: %w", err)
		}
		key, err := readAnswer(ctx, a.io.ReadSecret)
		fmt.Fprintln(a.io.Err) //nolint:errcheck // ends the prompt's line; a key read fine stands even if this fails
		if errors.Is(err, context.Canceled) {
			if a.io.RestoreTerminal != nil {
				a.io.RestoreTerminal() // the abandoned read left echo off
			}
			return "", false, noKeyStored()
		}
		if err != nil {
			return "", false, chainstack.Invalid(fmt.Sprintf("can't read the API key: %v", err), pipeHint)
		}
		if key = strings.TrimSpace(key); key != "" {
			return key, false, nil
		}
		return "", false, chainstack.Invalid("no API key entered", "Paste the key from the Chainstack console at the prompt.")
	case envKey != "":
		return envKey, true, nil
	default:
		return "", false, chainstack.Invalid("no API key provided", pipeHint)
	}
}

// jsonStderr reports whether stderr carries JSON lines: the output is JSON or
// YAML.
func (a *app) jsonStderr() bool {
	f := a.printer().Format
	return f == chainstack.FormatJSON || f == chainstack.FormatYAML
}

// noKeyStored is auth login's error when Ctrl-C stops it.
func noKeyStored() *chainstack.Error {
	return &chainstack.Error{Code: chainstack.CodeInterrupted, Message: "interrupted; no key was stored", Exit: chainstack.ExitInterrupted}
}

func (a *app) runStatus(cmd *cobra.Command, _ []string) error {
	current, err := a.apiContext()
	if err != nil {
		return err
	}
	org, err := a.client(current.APIURL, current.APIKey).GetOrganizationV2(cmd.Context())
	if err != nil {
		return apiError(err, current)
	}
	obj, rows := statusResult(org, current.APIURL, current.APIKey, current.KeySource)
	return a.printer().Resource(obj, rows)
}

func (a *app) runLogout(*cobra.Command, []string) error {
	cfg, current, err := a.currentContext()
	if err != nil {
		return err
	}
	obj := chainstack.NewObject().Set("context", current.Name).Set("key_removed", false)
	if err := a.printer().CheckFields(obj); err != nil {
		return err
	}
	removed := cfg.RemoveKey(current.Name)
	if removed {
		if err := cfg.Save(); err != nil {
			return err
		}
		a.printer().Success("Removed the stored API key for context %q", current.Name)
	}
	if strings.TrimSpace(a.io.Getenv(chainstack.EnvAPIKey)) != "" {
		a.printer().Warning("CHAINSTACK_API_KEY is set, so commands still use it.")
	}
	obj.Set("key_removed", removed)
	rows := []chainstack.Row{
		{Field: "context", Label: "CONTEXT", Value: current.Name},
		{Field: "key_removed", Label: "KEY REMOVED", Value: yesNo(removed)},
	}
	return a.printer().Resource(obj, rows)
}

// statusResult is what auth status and auth login return. org is nil when the
// key wasn't checked.
func statusResult(org json.RawMessage, apiURL, key, source string) (*chainstack.Object, []chainstack.Row) {
	var prefix any
	prefixLabel := "-"
	if p := cloudapi.KeyPrefix(key); p != "" {
		prefix, prefixLabel = p, p+"…"
	}
	obj := chainstack.NewObject().
		Set("organization", org).
		Set("api_url", apiURL).
		Set("key_prefix", prefix).
		Set("key_source", source)
	rows := []chainstack.Row{
		{Field: "organization", Label: "ORGANIZATION", Value: organizationLabel(org)},
		{Field: "api_url", Label: "API URL", Value: apiURL},
		{Field: "key_prefix", Label: "KEY", Value: prefixLabel},
		{Field: "key_source", Label: "KEY SOURCE", Value: source},
	}
	return obj, rows
}

func organizationLabel(org json.RawMessage) string {
	if len(org) == 0 {
		return "not checked (--no-verify)"
	}
	var o cloudapi.Organization
	if err := json.Unmarshal(org, &o); err != nil || o.Name == "" {
		return o.ID
	}
	return fmt.Sprintf("%s (%s)", o.Name, o.ID)
}

// apiError classifies an API failure, with a fix that names the key's source
// when the key was rejected.
func apiError(err error, current chainstack.Context) *chainstack.Error {
	e := chainstack.FromAPI(err)
	if e.Exit == chainstack.ExitAuth {
		e.Hint = "Run `chainstack auth login` with a valid key."
		if current.KeySource == chainstack.KeySourceEnv {
			e.Hint = "CHAINSTACK_API_KEY was rejected: set a valid key, or unset it to use the stored one."
			if current.IgnoredStoredKey == "" { // no other key to fall back to
				e.Hint = "CHAINSTACK_API_KEY was rejected. Unset it, remove it from your shell profile, " +
					"then run `chainstack auth login`."
			}
		}
	}
	return e
}

func checkAPIURL(apiURL string) error {
	u, err := url.Parse(apiURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return chainstack.Invalid("CHAINSTACK_API_URL isn't an http or https URL",
			"Set it to a URL like "+chainstack.DefaultAPIURL+", or unset it to use that one.")
	}
	return nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
