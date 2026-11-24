// Package cloudapi is the client for the Chainstack platform API
// (https://api.chainstack.com): the Bearer transport, its safety checks
// (redirects, retries, unconfirmed writes), paging, and the resource calls the
// chainstack commands make.
package cloudapi

import "strings"

const (
	// DefaultAPIURL is the public API host. The version segment (v1/v2) is
	// appended per resource by the client, not stored here.
	DefaultAPIURL = "https://api.chainstack.com"

	// EnvAPIKey overrides the stored key (CI / ad-hoc use).
	EnvAPIKey = "CHAINSTACK_API_KEY" //nolint:gosec // G101: env var name, not a credential
)

// KeyPrefix returns the public prefix of a "<prefix>.<secret>" API key, used
// for display so the secret half is never shown.
func KeyPrefix(key string) string {
	if i := strings.IndexByte(key, '.'); i > 0 {
		return key[:i]
	}
	return ""
}
