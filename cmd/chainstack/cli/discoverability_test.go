package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGet_HasAShowAlias(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})
	require.Equal(t, 0, h.run(create()...).code)

	for _, args := range [][]string{
		{"nodes", "show", "ND-1"},
		{"node", "show", "ND-1"},
		{"projects", "show", "PR-1"},
	} {
		res := h.run(args...)
		require.Equal(t, 0, res.code, "%v: %s", args, res.err)
		assert.NotEmpty(t, decode(t, res.out)["id"], args)
	}
}

func TestRoot_VersionFlag(t *testing.T) {
	res := newHarness(t, "").run("--version")

	require.Equal(t, 0, res.code, res.err)
	assert.Equal(t, "chainstack dev\n", res.out)
}

func TestRoot_HelpSaysListsAreObjects(t *testing.T) {
	res := newHarness(t, "").run("--help")

	assert.Contains(t, res.out, `{"schema", "items", "has_more"}, not an array`)
	assert.Contains(t, res.out, "jq '.items[].id'")
}

func TestDeploymentOptions_ANetworkNameThatMatchesNothingGetsCloseNames(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run("deployment-options", "list", "--network", "ethereum-sepolia")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, items(t, res.out))
	assert.Contains(t, res.err, `No deployment option is on a network named \"ethereum-sepolia\". Networks with close names: ethereum-sepolia-testnet.`)

	res = h.run("deployment-options", "list", "--network", "zzz-unknown-net")
	assert.Contains(t, res.err, "Run `chainstack deployment-options list` for the networks the organization can deploy.")

	res = h.run("deployment-options", "list", "--network", "ethereum-sepolia-testnet")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, res.err, "a name that matches says nothing")

	// The network exists, but another filter leaves it out: say so, not "no such network"
	res = h.run("deployment-options", "list", "--network", "ethereum-sepolia-testnet", "--cloud", "CC-9999")
	require.Equal(t, 0, res.code, res.err)
	assert.Empty(t, items(t, res.out))
	assert.NotContains(t, res.err, "No deployment option is on a network named")
	assert.Contains(t, res.err, `Network \"ethereum-sepolia-testnet\" is offered, but not with the --cloud or --protocol given.`)
}

func TestNodesCreate_AMistypedNetworkGetsCloseNames(t *testing.T) {
	api := newNodeWritesAPI(t)
	h := projectsHarness(t, &projectsAPI{fakeAPI: api.fakeAPI})

	res := h.run("nodes", "create", "--name", "x", "--project", "PR-1", "--network", "ethereum-sepolia")

	assert.Equal(t, 1, res.code)
	assert.Contains(t, errorOf(t, res.err)["hint"], "Networks with close names: ethereum-sepolia-testnet.")
	assert.Zero(t, api.count())
}

func TestFlagMistakes_NameTheFix(t *testing.T) {
	h := newHarness(t, newFakeAPI(t, nil).URL)
	for _, tc := range []struct {
		args    []string
		message string
		hint    string
	}{
		{[]string{"deployment-options", "list", "--markdown"}, "unknown flag: --markdown", "Pass -o markdown; only JSON has a shorthand flag, --json."},
		{[]string{"nodes", "list", "--YAML"}, "unknown flag", "Pass -o yaml; only JSON has a shorthand flag, --json."},
		{[]string{"nodes", "list", "--naem", "x"}, "unknown flag: --naem", "Did you mean --name?"},
		{[]string{"nodes", "create", "--reuse-existin"}, "unknown flag: --reuse-existin", "Did you mean --reuse-existing?"},
		{[]string{"nodes", "list", "--zzzzzz"}, "unknown flag: --zzzzzz", "Run `chainstack nodes list --help` for usage."},
		{[]string{"deployment-options", "list", "-o", "--markdown"}, "unknown output format in --output", "Pass -o markdown, without the dashes."},
		{[]string{"deployment-options", "list", "table"}, "`chainstack deployment-options list` takes no arguments: \"table\" is an output format", "Pass -o table."},
		{[]string{"nodes", "list", "--naem=abcd1234.a-secret"}, "unknown flag: --naem", "Did you mean --name?"}, // named; its value isn't
		{[]string{"nodes", "list", "--abcd1234.a-secret"}, "unknown flag", "Run `chainstack nodes list --help` for usage."},
		{[]string{"nodes", "list", "--Ab12Cd34-a-secret"}, "unknown flag", "Run `chainstack nodes list --help` for usage."},
		{[]string{"nodes", "list", "--abcd1234.a-secret=x"}, "unknown flag", "Run `chainstack nodes list --help` for usage."},
		{[]string{"nodes", "list", "abcd1234.a-secret"}, "`chainstack nodes list` takes no arguments (got 1, not shown in case one is a secret)", "Run `chainstack nodes list --help` for usage."},
	} {
		res := h.run(tc.args...)
		assert.Equal(t, 1, res.code, tc.args)
		errObj := errorOf(t, res.err)
		assert.Equal(t, tc.message, errObj["message"], tc.args)
		assert.Equal(t, tc.hint, errObj["hint"], tc.args)
		assert.NotContains(t, res.err, "a-secret", "an argument that isn't a format is never shown")
	}
}
