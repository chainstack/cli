package cloudapi_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/cloudapi"
)

func TestKeyPrefix(t *testing.T) {
	cases := map[string]string{
		"AB12.secret": "AB12",
		"nodot":       "",
		".leading":    "",
	}
	for in, want := range cases {
		require.Equalf(t, want, cloudapi.KeyPrefix(in), "KeyPrefix(%q)", in)
	}
}
