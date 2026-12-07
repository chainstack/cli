package cli

import (
	"net/netip"
	"strings"
	"unicode"

	"github.com/chainstack/cli/internal/chainstack"
)

// The access rule types, as the API names them.
const (
	ruleTypeIP     = "ip"
	ruleTypeOrigin = "origin"
)

// checkRuleValue refuses a value an access rule of ruleType can't take, before
// any request, so a dry run says what the write would. An ip rule takes one
// IPv4 or IPv6 address, as the API's IP address field does: not a range, a
// zone or a mistyped address. An origin rule takes *, or a host name with *.
// for its subdomains, and no scheme, path or space: a browser's Origin header
// never has a path, so a rule with one would never match. Anything else, such
// as a port, is left to the API. The error doesn't repeat the value.
func checkRuleValue(ruleType, value string) error {
	hostHint := "Pass the host name alone, as in example.com, *.example.com for it and its subdomains, or * for any origin."
	switch ruleType {
	case ruleTypeIP:
		if addr, err := netip.ParseAddr(value); err != nil || addr.Zone() != "" {
			return chainstack.Invalid("--value isn't a single IP address, which an ip rule needs",
				"Pass one IPv4 or IPv6 address, as in 203.0.113.7; a range such as 203.0.113.0/24 isn't one.")
		}
	case ruleTypeOrigin:
		switch {
		case strings.Contains(value, "://"):
			return chainstack.Invalid("--value has a scheme, such as https://, which an origin rule doesn't take", hostHint)
		case strings.Contains(value, "/"):
			return chainstack.Invalid("--value has a path, which an origin rule can't match: a browser's Origin header never has one", hostHint)
		case strings.ContainsFunc(value, unicode.IsSpace):
			return chainstack.Invalid("--value has a space, which an origin can't", hostHint)
		}
	}
	return nil
}
