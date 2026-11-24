package cli_test

import (
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/cmd/chainstack/cli"
)

// callerAPI records each request's User-Agent and invocation id.
type callerAPI struct {
	*fakeAPI
	mu   sync.Mutex
	seen [][2]string // user agent, invocation id
}

func newCallerAPI(t *testing.T) *callerAPI {
	t.Helper()
	api := &callerAPI{}
	api.fakeAPI = newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.seen = append(api.seen, [2]string{r.Header.Get("User-Agent"), r.Header.Get("Chainstack-Invocation-Id")})
		api.mu.Unlock()
		switch {
		case r.URL.Path == organizationPath:
			_, _ = w.Write([]byte(`{"id":"RG-1","name":"Acme"}`))
		case r.URL.Path == projectsPath && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"count":0,"next":null,"previous":null,"results":[]}`))
		case r.URL.Path == projectsPath && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"PR-1","name":"staging"}`))
		case r.URL.Path == "/v2/projects/PR-1/":
			_, _ = w.Write([]byte(`{"id":"PR-1","name":"staging"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return api
}

func (api *callerAPI) take() [][2]string {
	api.mu.Lock()
	defer api.mu.Unlock()
	seen := api.seen
	api.seen = nil
	return seen
}

const organizationPath = "/v2/organization/"

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestCaller_UserAgentAndInvocation(t *testing.T) {
	api := newCallerAPI(t)
	h := newHarness(t, api.URL)
	h.env["CHAINSTACK_API_KEY"] = goodKey

	require.Equal(t, 0, h.run("projects", "create", "--name", "staging").code)
	seen := api.take()
	require.Len(t, seen, 2, "the duplicate check, then the create")
	for _, s := range seen {
		assert.Contains(t, s[0], ") cmd/projects-create")
		assert.NotContains(t, s[0], "agent/", "no agent in this environment")
		assert.Equal(t, seen[0][1], s[1], "one id for the whole run")
	}
	assert.Regexp(t, uuidV4, seen[0][1])

	require.Equal(t, 0, h.run("project", "show", "PR-1").code)
	seen = api.take()
	require.Len(t, seen, 1)
	assert.Contains(t, seen[0][0], ") cmd/projects-get", "the canonical names, not the aliases")
	assert.NotEmpty(t, seen[0][1])

	h.env["CLAUDECODE"] = "1"
	require.Equal(t, 0, h.run("auth", "status").code)
	first := api.take()
	require.Equal(t, 0, h.run("auth", "status").code)
	second := api.take()
	assert.True(t, strings.HasSuffix(first[0][0], ") cmd/auth-status agent/claude-code"), first[0][0])
	assert.NotEqual(t, first[0][1], second[0][1], "a new id for each run")
}

func TestDetectAgent(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"nothing", map[string]string{}, ""},

		// One marker per agent.
		{"amp", map[string]string{"AGENT": "amp"}, "amp"},
		{"amp thread", map[string]string{"AMP_CURRENT_THREAD_ID": "T-1"}, "amp"},
		{"codex", map[string]string{"CODEX_THREAD_ID": "t-1"}, "codex"},
		{"codex ci", map[string]string{"CODEX_CI": "1"}, "codex"},
		{"codex sandbox", map[string]string{"CODEX_SANDBOX": "seatbelt"}, "codex"},
		{"gemini", map[string]string{"GEMINI_CLI": "1"}, "gemini-cli"},
		{"qwen", map[string]string{"QWEN_CODE": "1"}, "qwen-code"},
		{"copilot cli", map[string]string{"COPILOT_CLI": "1"}, "github-copilot"},
		{"copilot agent", map[string]string{"COPILOT_AGENT_SESSION_ID": "s-1"}, "github-copilot"},
		{"opencode", map[string]string{"OPENCODE": "1"}, "opencode"},
		{"grok", map[string]string{"GROK_AGENT": "1"}, "grok"},
		{"hermes", map[string]string{"HERMES_AGENT": "true"}, "hermes"},
		{"openclaw", map[string]string{"OPENCLAW_SHELL": "exec"}, "openclaw"},
		{"goose", map[string]string{"GOOSE_TERMINAL": "1"}, "goose"},
		{"goose by name", map[string]string{"AGENT": "goose"}, "goose"},
		{"pi", map[string]string{"PI_CODING_AGENT": "true"}, "pi"},
		{"antigravity", map[string]string{"ANTIGRAVITY_AGENT": "1"}, "antigravity"},
		{"augment", map[string]string{"AUGMENT_AGENT": "1"}, "augment"},
		{"kiro", map[string]string{"KIRO_SESSION_ID": "k-1"}, "kiro"},
		{"cursor", map[string]string{"CURSOR_AGENT": "1"}, "cursor"},
		{"cursor agent exec", map[string]string{"CURSOR_EXTENSION_HOST_ROLE": "agent-exec"}, "cursor"},
		{"cline", map[string]string{"CLINE_ACTIVE": "true"}, "cline"},
		{"claude code", map[string]string{"CLAUDECODE": "1"}, "claude-code"},
		{"claude code sdk", map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-ts"}, "claude-code"},
		{"codex launcher", map[string]string{"CODEX_INTERNAL_ORIGINATOR_OVERRIDE": "codex_vscode"}, "codex"},
		{"warp", map[string]string{"OZ_RUN_ID": "r-1"}, "warp"},

		// A person, not an agent.
		{"opencode's own terminal", map[string]string{"OPENCODE": "1", "OPENCODE_TERMINAL": "1", "AGENT": "1"}, ""},
		{"grok as a user setting", map[string]string{"GROK_AGENT": "my-reviewer"}, ""},
		{"openclaw ! command", map[string]string{"OPENCLAW_SHELL": "tui-local"}, ""},
		{"cursor's terminal", map[string]string{"CURSOR_TRACE_ID": "x", "TERM_PROGRAM": "vscode"}, ""},
		{"antigravity's IDE", map[string]string{"ANTIGRAVITY_CLI_ALIAS": "agy"}, ""},
		{"an empty marker", map[string]string{"CLAUDECODE": ""}, ""},

		// One agent inside another: the one running the command wins.
		{"codex started from claude code", map[string]string{
			"CODEX_THREAD_ID": "t-1", "CLAUDECODE": "1", "CLAUDE_CODE_ENTRYPOINT": "cli", "AI_AGENT": "claude-code_2-1-331_agent",
		}, "codex"},
		{"amp, which also sets CLAUDECODE", map[string]string{"AGENT": "amp", "CLAUDECODE": "1"}, "amp"},
		{"claude code in cursor's terminal", map[string]string{"CLAUDECODE": "1", "AI_AGENT": "claude-code_2-1-331_agent", "CURSOR_TRACE_ID": "x"}, "claude-code"},
		{"claude code launched by warp", map[string]string{"CLAUDECODE": "1", "OZ_RUN_ID": "r-1"}, "claude-code"},
		{"an agent naming itself inside claude code", map[string]string{"AI_AGENT": "goose", "CLAUDECODE": "1"}, "goose"},
		// A known limit: markers can't show which agent started which.
		{"codex started from amp reads as amp", map[string]string{"AGENT": "amp", "CODEX_THREAD_ID": "t-1"}, "amp"},

		// Names an agent or wrapper gives itself.
		{"claude code's AI_AGENT", map[string]string{"AI_AGENT": "claude-code_2-1-331_agent"}, "claude-code"},
		{"copilot's AI_AGENT", map[string]string{"AI_AGENT": "github_copilot_vscode_agent"}, "github-copilot"},
		{"hermes' AI_AGENT", map[string]string{"AI_AGENT": "hermes-agent"}, "hermes"},
		{"cursor cli's AI_AGENT", map[string]string{"AI_AGENT": "cursor-cli"}, "cursor"},
		{"a version after a slash", map[string]string{"AI_AGENT": "goose/1.2.0"}, "goose"},
		{"a version after an at", map[string]string{"AI_AGENT": "Some Agent@2.0"}, "some-agent"},
		{"AGENT=1 isn't a name", map[string]string{"AGENT": "1"}, ""},
		{"AGENT=true isn't a name", map[string]string{"AGENT": "true"}, ""},
		{"a known name in AGENT", map[string]string{"AGENT": "crush"}, "crush"},
		{"any other AGENT is never sent", map[string]string{"AGENT": "alice@example.com"}, ""},
		{"a build agent's AGENT", map[string]string{"AGENT": "build-agent-01"}, ""},
		{"CHAINSTACK_AGENT wins", map[string]string{"CHAINSTACK_AGENT": "Acme Deploy Bot", "CLAUDECODE": "1"}, "acme-deploy-bot"},
		{"a bad CHAINSTACK_AGENT is ignored", map[string]string{"CHAINSTACK_AGENT": "7", "CLAUDECODE": "1"}, "claude-code"},
	} {
		got := cli.DetectAgent(func(k string) string { return tc.env[k] })
		assert.Equal(t, tc.want, got, tc.name)
	}
}
