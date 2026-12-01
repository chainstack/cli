package chainstack_test

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
)

const (
	authKey      = "k1k1k1k1k1k1k1k1k1k1k1k1k1k1k1k1" // 32 letters and digits, as in production
	authPassword = "p4ssw0rd-value"
	orphanToken  = "t3t3t3t3t3t3t3t3t3t3t3t3t3t3t3t3"
)

// v2Node and v1Node are one node as v2 and v1 send it, keys in the APIs' order.
var (
	v2Node = `{"id":"ND-1","name":"eth-main","network":"ethereum-mainnet","protocol":"ethereum","project":"PR-1",` +
		`"cloud":"CC-0016","region":"global1","provider":"chainstack_global","status":"running",` +
		`"details":{"api_namespaces":["eth","net"],"https_endpoint":"https://nd-1.p2pify.com/` + authKey + `",` +
		`"wss_endpoint":"wss://ws-nd-1.p2pify.com/` + authKey + `","grpc_endpoint":"nd-1.p2pify.com:443",` +
		`"grpc_x_token":"` + authKey + `","toncenter_api_v2":"https://nd-1.p2pify.com/` + authKey + `/api/v2"},` +
		`"blockchain":"BC-000-000-008"}`
	v1Node = `{"id":"ND-1","name":"eth-main","organization":{"id":"RG-1"},"project":"PR-1","network":"NW-1",` +
		`"type":"shared","role":"peer","provider":"chainstack_global","region":"global1","status":"running",` +
		`"configuration":{"client":"geth","archive":false,"extra_namespaces":[],"shard":null},` +
		`"details":{"mode":"full","version":"1.0","auth_username":"user1","auth_password":"` + authPassword + `",` +
		`"auth_key":"` + authKey + `","https_endpoint":"https://nd-1.p2pify.com/` + authKey + `"},` +
		`"created_at":"2026-01-02T03:04:05.000000Z","creator":{"id":"UR-1","email":"dev@example.com"}}`
)

func nodeJSON(t *testing.T, node *chainstack.Object) string {
	t.Helper()
	b, err := json.Marshal(node)
	require.NoError(t, err)
	return string(b)
}

func TestNodeFrom_FieldsInOrder(t *testing.T) {
	node, err := chainstack.NodeFrom(json.RawMessage(v2Node), json.RawMessage(v1Node))

	require.NoError(t, err)
	assert.Equal(t, []string{
		"id", "name", "status", "project", "protocol", "network", "blockchain", "cloud", "region", "provider",
		"type", "role", "archive", "client", "created_at", "creator",
		"api_namespaces", "https_endpoint", "wss_endpoint", "grpc_endpoint", "grpc_x_token", "toncenter_api_v2",
		"auth_username", "auth_password", "auth_key",
	}, node.Keys(), "v2's fields, v1's, details in the API's order, then credentials; no organization, mode, version or shard")
	got := nodeJSON(t, node)
	assert.Contains(t, got, `"network":"ethereum-mainnet"`, "v2's network, not v1's id")
	assert.Contains(t, got, `"archive":false`)
	assert.Contains(t, got, `"client":"geth"`)
	assert.Contains(t, got, `"creator":{"id":"UR-1","kind":"console"}`)
	assert.Contains(t, got, `"api_namespaces":["eth","net"]`)
}

func TestNodeFrom_ANodeV1DoesntHaveGetsNull(t *testing.T) {
	node, err := chainstack.NodeFrom(json.RawMessage(v2Node), nil)

	require.NoError(t, err)
	got := nodeJSON(t, node)
	for _, field := range []string{"type", "role", "archive", "client", "created_at", "creator", "auth_username", "auth_password", "auth_key"} {
		assert.Contains(t, got, `"`+field+`":null`)
	}
	value, _ := node.Get("type")
	assert.Equal(t, "-", chainstack.Display(value), "a table shows -")
}

func TestNodeFrom_V2Wins(t *testing.T) {
	// v2 starts sending type, adds a field and a details key named like a field.
	v2 := `{"id":"ND-1","name":"eth-main","type":"dedicated","new_field":"kept","details":{"name":"from-details","status":"x"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1Node))

	require.NoError(t, err)
	got := nodeJSON(t, node)
	assert.Contains(t, got, `"type":"dedicated"`, "v2's value, in v1's place")
	assert.Contains(t, got, `"name":"eth-main"`, "the top-level field, not the details key")
	assert.NotContains(t, got, "from-details")
	keys := node.Keys()
	assert.Less(t, indexOf(keys, "new_field"), indexOf(keys, "type"), "a new v2 field comes after v2's fields")
	assert.Equal(t, indexOf(keys, "provider")+2, indexOf(keys, "type"))
	assert.Equal(t, `"blockchain":null`, `"blockchain":`+jsonOf(t, node, "blockchain"), "v2's fields are always there")
}

func TestNodeFrom_RejectsWhatIsntANode(t *testing.T) {
	_, err := chainstack.NodeFrom(json.RawMessage(`[1]`), nil)
	assert.Equal(t, chainstack.CodeServerError, chainstack.AsError(err).Code)

	_, err = chainstack.NodeFrom(json.RawMessage(v2Node), json.RawMessage(`{"configuration":"geth"}`))
	assert.Equal(t, chainstack.CodeServerError, chainstack.AsError(err).Code)
}

func TestMaskCredentials(t *testing.T) {
	node, err := chainstack.NodeFrom(json.RawMessage(v2Node), json.RawMessage(v1Node))
	require.NoError(t, err)

	require.NoError(t, chainstack.MaskCredentials(node))

	got := nodeJSON(t, node)
	assert.NotContains(t, got, authKey)
	assert.NotContains(t, got, authPassword)
	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_key"), "by name")
	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_password"))
	assert.Equal(t, `"****"`, jsonOf(t, node, "grpc_x_token"))
	assert.Equal(t, `"https://nd-1.p2pify.com/****"`, jsonOf(t, node, "https_endpoint"), "the node's key, in a URL")
	assert.Equal(t, `"wss://ws-nd-1.p2pify.com/****"`, jsonOf(t, node, "wss_endpoint"))
	assert.Equal(t, `"https://nd-1.p2pify.com/****/api/v2"`, jsonOf(t, node, "toncenter_api_v2"))
	assert.Equal(t, `"user1"`, jsonOf(t, node, "auth_username"), "the username shows")
	assert.Equal(t, `"nd-1.p2pify.com:443"`, jsonOf(t, node, "grpc_endpoint"))
	assert.Equal(t, `["eth","net"]`, jsonOf(t, node, "api_namespaces"))
	assert.Contains(t, got, `"creator":{"id":"UR-1","kind":"console"}`, "the creator without personal data")
	assert.Equal(t, `false`, jsonOf(t, node, "archive"))
}

func TestMaskCredentials_TheNodesOwnValuesAnywhere(t *testing.T) {
	// A field the URL rule wouldn't catch: not a URL, and the key is mid-string.
	v2 := `{"id":"ND-1","details":{"https_endpoint":"https://nd-1.p2pify.com/` + authKey + `",` +
		`"note":"token=` + authKey + `;","basic":"https://user1:` + authPassword + `@nd-1.p2pify.com"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1Node))
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"token=****;"`, jsonOf(t, node, "note"))
	assert.Equal(t, `"https://user1:****@nd-1.p2pify.com"`, jsonOf(t, node, "basic"))
}

func TestMaskCredentials_URLTokensWithoutV1(t *testing.T) {
	// v1 doesn't have the node, so its key is unknown: the URL rule masks it.
	v2 := `{"id":"ND-3","details":{` +
		`"https_endpoint":"https://nd-3.p2pify.com/` + orphanToken + `",` +
		`"toncenter_api_v3":"https://nd-3.p2pify.com/` + orphanToken + `/api/v3?x=1#top",` +
		`"query":"https://nd-3.p2pify.com/rpc?api_key=` + orphanToken + `&chain=1",` +
		`"userinfo":"https://user:short@nd-3.p2pify.com/",` +
		`"short":"https://nd-3.p2pify.com/abc123/api/v2",` +
		`"long_but_not_a_token":"https://nd-3.p2pify.com/` + strings.Repeat("ab-", 10) + `",` +
		`"username":"https://` + orphanToken + `@nd-3.p2pify.com/x",` +
		`"bare_query":"https://h/rpc?` + orphanToken + `",` +
		`"nested_query":"https://h/rpc?a=b=` + orphanToken + `",` +
		`"fragment":"https://h/x#` + orphanToken + `",` +
		`"extension":"https://h/` + orphanToken + `.json",` +
		`"matrix":"https://h/` + orphanToken + `;x=1",` +
		`"two_urls":"see https://h/` + orphanToken + `, and wss://h2/` + orphanToken + ` now",` +
		`"long_host":"https://` + orphanToken + `.example.com/x",` +
		`"user_and_password":"https://` + orphanToken + `:pw@h/",` +
		`"text":"` + orphanToken + `"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), nil)
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"https://nd-3.p2pify.com/****"`, jsonOf(t, node, "https_endpoint"))
	assert.Equal(t, `"https://nd-3.p2pify.com/****/api/v3?x=1#top"`, jsonOf(t, node, "toncenter_api_v3"))
	assert.Equal(t, `"https://nd-3.p2pify.com/rpc?api_key=****&chain=1"`, jsonOf(t, node, "query"))
	assert.Equal(t, `"https://user:****@nd-3.p2pify.com/"`, jsonOf(t, node, "userinfo"))
	assert.Equal(t, `"https://nd-3.p2pify.com/abc123/api/v2"`, jsonOf(t, node, "short"), "short segments stay")
	assert.Contains(t, jsonOf(t, node, "long_but_not_a_token"), "ab-ab-", "only letters and digits")
	assert.Equal(t, `"https://****@nd-3.p2pify.com/x"`, jsonOf(t, node, "username"))
	assert.Equal(t, `"https://h/rpc?****"`, jsonOf(t, node, "bare_query"))
	assert.Equal(t, `"https://h/rpc?a=b=****"`, jsonOf(t, node, "nested_query"))
	assert.Equal(t, `"https://h/x#****"`, jsonOf(t, node, "fragment"))
	assert.Equal(t, `"https://h/****.json"`, jsonOf(t, node, "extension"))
	assert.Equal(t, `"https://h/****;x=1"`, jsonOf(t, node, "matrix"))
	assert.Equal(t, `"see https://h/****, and wss://h2/**** now"`, jsonOf(t, node, "two_urls"))
	assert.Equal(t, `"https://`+orphanToken+`.example.com/x"`, jsonOf(t, node, "long_host"), "the host stays")
	assert.Equal(t, `"https://****:****@h/"`, jsonOf(t, node, "user_and_password"))
	assert.Equal(t, `"`+orphanToken+`"`, jsonOf(t, node, "text"), "the URL rule is for URLs")
	assert.Equal(t, `null`, jsonOf(t, node, "auth_key"), "null stays null")
}

func TestMaskCredentials_LongestSecretFirst(t *testing.T) {
	// The password is the key's first 8 characters. Masked first, it would
	// leave the key's other 20 showing — too short for the URL rule, and this
	// isn't a URL anyway.
	key := "abcdefgh" + "ijklmnopqrstuvwxyz01"
	v1 := `{"id":"ND-1","details":{"auth_password":"abcdefgh","auth_key":"` + key + `"}}`
	v2 := `{"id":"ND-1","details":{"note":"key ` + key + `"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1))
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"key ****"`, jsonOf(t, node, "note"))
}

func TestMaskCredentials_EscapedSecrets(t *testing.T) {
	password := "p/w+1234:5678"
	v1 := `{"id":"ND-1","details":{"auth_password":"` + password + `"}}`
	v2 := `{"id":"ND-1","details":{"path":"https://h/` + url.PathEscape(password) + `/rpc",` +
		`"query":"https://h/rpc?pw=` + url.QueryEscape(password) + `"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1))
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"https://h/****/rpc"`, jsonOf(t, node, "path"))
	assert.Equal(t, `"https://h/rpc?pw=****"`, jsonOf(t, node, "query"))
}

func TestMaskCredentials_NamesAtAnyDepthAndCase(t *testing.T) {
	v2 := `{"id":"ND-1","details":{"connection":{"user":"u","Auth_Password":"nested-secret-123","keys":[{"GRPC_X_TOKEN":"g1g1g1g1g1"}]},` +
		`"AUTH_KEY":"short1","note":"was nested-secret-123"}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), nil)
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Contains(t, nodeJSON(t, node), `"connection":{"user":"u","Auth_Password":"****","keys":[{"GRPC_X_TOKEN":"****"}]}`)
	assert.Equal(t, `"****"`, jsonOf(t, node, "AUTH_KEY"))
	assert.Equal(t, `"was ****"`, jsonOf(t, node, "note"), "a nested credential's value, elsewhere")
}

func TestMaskCredentials_NumericCredentials(t *testing.T) {
	v1 := `{"id":"ND-1","details":{"auth_key":1234567890123456}}`
	v2 := `{"id":"ND-1","name":"token=1234567890123456","details":{"count":1234567890123456.0}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1))
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_key"))
	assert.Equal(t, `"token=****"`, jsonOf(t, node, "name"))
	assert.Equal(t, `1234567890123456.0`, jsonOf(t, node, "count"), "a number that isn't a credential stays a number")
}

func TestMaskCredentials_ShortAndEmptyCredentials(t *testing.T) {
	// Too short to mask wherever it appears, but its own field is still masked;
	// an empty one stays empty.
	v2 := `{"id":"ND-1","details":{"grpc_x_token":"","auth_token":"tk1","https_endpoint":"https://nd-1.p2pify.com/"}}`
	v1 := `{"id":"ND-1","details":{"auth_password":"pw12","auth_key":7}}`

	node, err := chainstack.NodeFrom(json.RawMessage(v2), json.RawMessage(v1))
	require.NoError(t, err)
	require.NoError(t, chainstack.MaskCredentials(node))

	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_password"))
	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_key"), "whatever its type")
	assert.Equal(t, `"****"`, jsonOf(t, node, "auth_token"))
	assert.Equal(t, `""`, jsonOf(t, node, "grpc_x_token"))
	assert.Equal(t, `"https://nd-1.p2pify.com/"`, jsonOf(t, node, "https_endpoint"))
}

func jsonOf(t *testing.T, node *chainstack.Object, field string) string {
	t.Helper()
	value, ok := node.Get(field)
	require.True(t, ok, field)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // as the CLI writes JSON
	require.NoError(t, enc.Encode(value))
	return strings.TrimSuffix(buf.String(), "\n")
}

func indexOf(keys []string, key string) int {
	for i, k := range keys {
		if k == key {
			return i
		}
	}
	return -1
}

func TestNodeKind_InTheDocsWordsWhateverTheAPISends(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for _, tc := range []struct {
		name     string
		apiType  any
		provider string
		want     any
	}{
		{"shared on a Global provider is global", raw(`"shared"`), "chainstack_global", "global"},
		{"the partner's Global Nodes too", raw(`"shared"`), "chainstack_partner", "global"},
		{"any case", raw(`"Shared"`), "chainstack_global", "global"},
		{"shared elsewhere passes through", raw(`"shared"`), "chainstack_managed", raw(`"shared"`)},
		{"dedicated stays", raw(`"dedicated"`), "gcloud", raw(`"dedicated"`)},
		{"the docs' word, if the API starts sending it, stays", raw(`"global"`), "chainstack_global", raw(`"global"`)},
		{"a value the CLI doesn't know passes through", raw(`"something_new"`), "chainstack_global", raw(`"something_new"`)},
		{"null stays null", nil, "chainstack_global", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, chainstack.NodeKind(tc.apiType, tc.provider))
		})
	}
}

// creator is an Object the CLI builds, not the API's JSON, and the API key's
// name in it is text a person chose: it's masked like every other field.
func TestMaskCredentials_TheCreatorsKeyName(t *testing.T) {
	for name, keyName := range map[string]string{
		"a URL with the node's token": "https://nd-1.p2pify.com/" + authKey,
		"the node's password":         "copied " + authPassword,
		"a URL with another token":    "https://example.com/0123456789abcdefghijklmnopqrstuv",
	} {
		t.Run(name, func(t *testing.T) {
			v1 := strings.Replace(v1Node, `"creator":{"id":"UR-1","email":"dev@example.com"}`,
				`"creator":{"id":"UR-9","email":"0a1b@api-user.chainstack.com","first_name":"`+keyName+`"}`, 1)
			node, err := chainstack.NodeFrom(json.RawMessage(v2Node), json.RawMessage(v1))
			require.NoError(t, err)

			require.NoError(t, chainstack.MaskCredentials(node))

			got := nodeJSON(t, node)
			assert.Contains(t, got, `"kind":"api_key"`)
			assert.NotContains(t, got, authKey)
			assert.NotContains(t, got, authPassword)
			assert.NotContains(t, got, "0123456789abcdefghijklmnopqrstuv")
		})
	}
}
