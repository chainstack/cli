package cli

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// marker is one environment variable an agent sets: any non-empty value, or
// exactly value when it's set (case-insensitive).
type marker struct {
	name, value string
}

func (m marker) in(getenv func(string) string) bool {
	got := strings.TrimSpace(getenv(m.name))
	return got != "" && (m.value == "" || strings.EqualFold(got, m.value))
}

// agentRule names an agent when any of its markers is set, unless the
// variable in unless is set too.
type agentRule struct {
	agent   string
	markers []marker
	unless  string
}

// commandMarkers are set by an agent on the commands it runs, so they usually
// name the agent that ran this one even inside another agent's session: Codex
// started from Claude Code carries Claude Code's variables too. Markers can't
// show nesting for sure, since anything an agent starts inherits them, agents
// included, so whichever order is chosen misreads some pairing: Codex started
// from Amp reports amp. Names follow the
// Chainstack MCP server's client names. Each marker is used by at least two
// other CLIs' detection, or by one and confirmed in the agent's own code;
// markers an IDE also sets for a person typing in its terminal are left out.
var commandMarkers = []agentRule{
	{agent: "amp", markers: []marker{{"AGENT", "amp"}, {"AMP_CURRENT_THREAD_ID", ""}}}, // Amp also sets CLAUDECODE
	{agent: "codex", markers: []marker{{"CODEX_THREAD_ID", ""}, {"CODEX_CI", ""}, {"CODEX_SANDBOX", ""}, {"CODEX_SANDBOX_NETWORK_DISABLED", ""}}},
	{agent: "gemini-cli", markers: []marker{{"GEMINI_CLI", ""}}},
	{agent: "qwen-code", markers: []marker{{"QWEN_CODE", "1"}}},
	{agent: "github-copilot", markers: []marker{{"COPILOT_CLI", ""}, {"COPILOT_AGENT_SESSION_ID", ""}}},
	// OpenCode sets OPENCODE on its own process, so its built-in terminal for
	// a person has it too, with OPENCODE_TERMINAL.
	{agent: "opencode", markers: []marker{{"OPENCODE", ""}}, unless: "OPENCODE_TERMINAL"},
	{agent: "grok", markers: []marker{{"GROK_AGENT", "1"}}}, // other values are a user setting
	{agent: "hermes", markers: []marker{{"HERMES_AGENT", ""}}},
	{agent: "openclaw", markers: []marker{{"OPENCLAW_SHELL", "exec"}}}, // tui-local is a person's ! command
	{agent: "goose", markers: []marker{{"GOOSE_TERMINAL", "1"}, {"AGENT", "goose"}}},
	{agent: "pi", markers: []marker{{"PI_CODING_AGENT", "true"}}},
	{agent: "antigravity", markers: []marker{{"ANTIGRAVITY_AGENT", ""}}},
	{agent: "augment", markers: []marker{{"AUGMENT_AGENT", ""}}},
	{agent: "kiro", markers: []marker{{"KIRO_SESSION_ID", ""}}},
	{agent: "cursor", markers: []marker{{"CURSOR_AGENT", ""}, {"CURSOR_EXTENSION_HOST_ROLE", "agent-exec"}}},
	{agent: "cline", markers: []marker{{"CLINE_ACTIVE", ""}}},
}

// launcherMarkers are inherited by everything an agent starts, other agents
// included, so they come after commandMarkers and AI_AGENT: Warp's run id is
// passed to the agents Warp launches.
var launcherMarkers = []agentRule{
	{agent: "claude-code", markers: []marker{{"CLAUDECODE", ""}, {"CLAUDE_CODE_ENTRYPOINT", ""}}},
	{agent: "codex", markers: []marker{{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE", ""}}},
	{agent: "warp", markers: []marker{{"OZ_RUN_ID", ""}}},
}

// knownAIAgents maps the AI_AGENT values agents declare onto the same names,
// by prefix: Claude Code declares "claude-code_2-1-331_agent".
var knownAIAgents = []struct{ prefix, agent string }{
	{"claude-code", "claude-code"},
	{"github-copilot", "github-copilot"},
	{"github_copilot", "github-copilot"},
	{"hermes", "hermes"},
	{"gemini-cli", "gemini-cli"},
	{"gemini_cli", "gemini-cli"},
	{"cursor-cli", "cursor"},
	{"kiro-cli", "kiro"},
}

// agentValues are the AGENT values known to name an agent. AGENT is a generic
// name that people and other tools set too, so no other value is sent.
var agentValues = []string{"amp", "crush", "goose"}

// detectAgent names the AI agent running the CLI, or "" when there's none.
// In order: CHAINSTACK_AGENT, for a wrapper to name itself; the markers an
// agent sets on the commands it runs; AI_AGENT; markers inherited from a
// launcher; and a known AGENT value. Only the name leaves the machine, in the
// User-Agent.
func detectAgent(getenv func(string) string) string {
	if name := selfDeclared(getenv("CHAINSTACK_AGENT")); name != "" {
		return name
	}
	if name := firstRule(getenv, commandMarkers); name != "" {
		return name
	}
	if name := aiAgent(getenv("AI_AGENT")); name != "" {
		return name
	}
	if name := firstRule(getenv, launcherMarkers); name != "" {
		return name
	}
	if v := strings.ToLower(strings.TrimSpace(getenv("AGENT"))); slices.Contains(agentValues, v) {
		return v
	}
	return ""
}

func firstRule(getenv func(string) string, rules []agentRule) string {
	for _, r := range rules {
		if r.unless != "" && strings.TrimSpace(getenv(r.unless)) != "" {
			continue
		}
		for _, m := range r.markers {
			if m.in(getenv) {
				return r.agent
			}
		}
	}
	return ""
}

// aiAgent names the agent an AI_AGENT value declares: a known value by its
// name, otherwise the part before a version or kind ("goose/1.2",
// "name@2.0", "name_1-0_agent").
func aiAgent(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	for _, k := range knownAIAgents {
		if strings.HasPrefix(v, k.prefix) {
			return k.agent
		}
	}
	if i := strings.IndexAny(v, "_/@"); i > 0 {
		v = v[:i]
	}
	return selfDeclared(v)
}

// selfDeclared keeps a name an agent or wrapper gives itself only when it
// looks like one: letters, digits and dashes, starting with a letter, 2 to 32
// characters.
func selfDeclared(value string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) < 2 || len(name) > 32 || name[0] < 'a' || name[0] > 'z' || slices.Contains(notNames, name) {
		return ""
	}
	return name
}

// notNames are values of a self-declared variable that switch it on rather
// than name anything.
var notNames = strings.Fields("true yes on")

// commandName is the command a run executes as the User-Agent names it, such
// as "nodes-create": its path below the root, by canonical name, never an
// alias, an argument or a flag.
func commandName(cmd *cobra.Command) string {
	path := strings.Fields(cmd.CommandPath())
	if len(path) > 0 {
		path = path[1:] // the binary
	}
	return strings.Join(path, "-")
}

// invocation is the run's id, made once, so every request of one command
// carries the same one.
func (a *app) invocation() string {
	if a.invocationID == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "" // can't happen: crypto/rand.Read never fails; no id, no header
		}
		b[6] = b[6]&0x0f | 0x40 // version 4
		b[8] = b[8]&0x3f | 0x80 // RFC 9562 variant
		a.invocationID = fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	}
	return a.invocationID
}
