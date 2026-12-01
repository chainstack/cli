package chainstack_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
)

func TestCreatorOf_KeepsNoPersonalData(t *testing.T) {
	for raw, want := range map[string]string{
		`{"id":"UR-1","email":"dev@example.com","first_name":"Dev","last_name":"Eloper","organization":"RG-1"}`: `{"id":"UR-1","kind":"console"}`,
		`{"id":"UR-9","email":"0a1b2c3d@api-user.chainstack.com","first_name":"ci","last_name":""}`:             `{"id":"UR-9","kind":"api_key","api_key":"ci"}`,
		`{"id":"UR-9","email":"0A1B2C3D@API-USER.chainstack.com"}`:                                              `{"id":"UR-9","kind":"api_key"}`,
		`{"id":"UR-1"}`:       `{"id":"UR-1","kind":"unknown"}`,
		`{}`:                  `{"id":null,"kind":"unknown"}`,
		`null`:                `null`,
		`"dev@example.com"`:   `null`, // not an object: shown as nothing rather than passed through
		`["dev@example.com"]`: `null`,
	} {
		got, err := json.Marshal(chainstack.CreatorOf(json.RawMessage(raw)))
		require.NoError(t, err)
		assert.JSONEq(t, want, string(got), raw)
		assert.NotContains(t, string(got), "example.com", raw)
		assert.NotContains(t, string(got), "Eloper", raw)
	}
}

func TestCreatorOf_ReturnsWhatItMadeAsItIs(t *testing.T) {
	made := chainstack.CreatorOf(json.RawMessage(`{"id":"UR-1","email":"dev@example.com"}`))
	assert.Same(t, made, chainstack.CreatorOf(made))
}
