package cloudapi

import (
	"fmt"
	"os"
	"runtime"
	"strings"
)

// DefaultProduct is the User-Agent product token a client sends unless
// WithProduct sets another.
const DefaultProduct = "chainstack"

// InvocationHeader carries one id per run of the CLI on every request it
// makes, so the server can count a command once however many requests it
// takes: every page of a list, the checks before a write, --wait's polling.
const InvocationHeader = "Chainstack-Invocation-Id"

// maxTokenLength bounds the command and agent tokens.
const maxTokenLength = 40

// Caller is what calls the API, as the User-Agent names it.
type Caller struct {
	Product string // the binary, e.g. "chainstack"
	Command string // the command that runs, e.g. "nodes-create"; "" for none
	Agent   string // the AI agent running the CLI, e.g. "claude-code"; "" for none
}

// UserAgent returns the User-Agent the client sends, e.g.
// "chainstack/0.1.0 cloud (darwin/arm64) cmd/nodes-create agent/claude-code",
// with "; ci" inside the parentheses when ci is true. The server uses it to
// tell CLI traffic, and agent and CI use, apart from other API-key callers. It
// carries no user or organization data, and no argument or flag values.
func UserAgent(caller Caller, ver string, ci bool) string {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if ci {
		platform += "; ci"
	}
	ua := fmt.Sprintf("%s/%s cloud (%s)", caller.Product, strings.TrimPrefix(ver, "v"), platform)
	if command := token(caller.Command); command != "" {
		ua += " cmd/" + command
	}
	if agent := token(caller.Agent); agent != "" {
		ua += " agent/" + agent
	}
	return ua
}

// token makes a value fit to stand in a User-Agent: lowercase letters, digits,
// dots and dashes, any other run of characters a single dash, at most
// maxTokenLength long. An agent can name itself, so its name is never trusted
// as it comes.
func token(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= maxTokenLength {
			break
		}
	}
	return strings.Trim(b.String(), "-.")
}

// runningInCI reports whether the CI environment variable marks this run as a
// CI job (GitHub Actions and GitLab CI both set CI=true).
func runningInCI() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CI"))) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}

// WithProduct sets the User-Agent product token.
func WithProduct(product string) Option {
	return func(c *Client) {
		c.caller.Product = product
	}
}

// WithCaller sets the command and the AI agent the User-Agent names, and the
// id of this run, sent in InvocationHeader.
func WithCaller(command, agent, invocationID string) Option {
	return func(c *Client) {
		c.caller.Command = command
		c.caller.Agent = agent
		c.invocationID = invocationID
	}
}
