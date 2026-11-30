package chainstack

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Mask stands in for a credential.
const Mask = "****"

// The Node's fields, in order: v2's, then those only v1 has, then each key of
// v2's details, then v1's credentials. A field v2 starts returning keeps its
// place, with v2's value.
var (
	nodeV2Fields   = []string{"id", "name", "status", "project", "protocol", "network", "blockchain", "cloud", "region", "provider"}
	nodeV1Fields   = []string{"type", "role", "archive", "client", "created_at", "creator"}
	nodeAuthFields = []string{"auth_username", "auth_password", "auth_key"}
	// nodeLeftOut are v2 fields the Node doesn't carry: details is flattened,
	// and the organization is always the caller's.
	nodeLeftOut = []string{"details", "organization"}
)

// credentialFields are masked by name. auth_token isn't a Node field today;
// it's masked if v2 ever sends one.
var credentialFields = []string{"auth_password", "auth_key", "grpc_x_token", "auth_token"}

// minSecretLen is the shortest credential value masked wherever it appears,
// so a short one can't mangle unrelated text.
const minSecretLen = 8

// minTokenLen is the shortest run of letters and digits masked as a URL's
// token when the node's own credentials don't name it.
const minTokenLen = 24

// nodeV1 is what the Node takes from v1.
type nodeV1 struct {
	Type          json.RawMessage `json:"type"`
	Role          json.RawMessage `json:"role"`
	CreatedAt     json.RawMessage `json:"created_at"`
	Creator       json.RawMessage `json:"creator"`
	Configuration *struct {
		Archive json.RawMessage `json:"archive"`
		Client  json.RawMessage `json:"client"`
	} `json:"configuration"`
	Details *struct {
		AuthUsername json.RawMessage `json:"auth_username"`
		AuthPassword json.RawMessage `json:"auth_password"`
		AuthKey      json.RawMessage `json:"auth_key"`
	} `json:"details"`
}

func (n *nodeV1) field(name string) json.RawMessage {
	switch {
	case name == "type":
		return n.Type
	case name == "role":
		return n.Role
	case name == "created_at":
		return n.CreatedAt
	case name == "creator":
		return n.Creator
	case n.Configuration != nil && name == "archive":
		return n.Configuration.Archive
	case n.Configuration != nil && name == "client":
		return n.Configuration.Client
	case n.Details != nil && name == "auth_username":
		return n.Details.AuthUsername
	case n.Details != nil && name == "auth_password":
		return n.Details.AuthPassword
	case n.Details != nil && name == "auth_key":
		return n.Details.AuthKey
	}
	return nil
}

// NodeFrom builds the CLI's Node from v2's node and v1's, which is nil when
// v1 doesn't have the node: its v1 fields are then null. Where both have a
// field, v2's wins; a details key that matches a field already set is
// dropped.
func NodeFrom(v2, v1 json.RawMessage) (*Object, error) {
	top, err := ObjectFromJSON(v2)
	if err != nil {
		return nil, err
	}
	details := NewObject()
	if raw, ok := top.values["details"].(json.RawMessage); ok && !isNull(raw) {
		if details, err = ObjectFromJSON(raw); err != nil {
			return nil, err
		}
	}
	old := &nodeV1{}
	if v1 != nil {
		if err := json.Unmarshal(v1, old); err != nil {
			return nil, unreadable(err)
		}
	}

	node := NewObject()
	for _, field := range nodeV2Fields {
		node.Set(field, valueOf(top, field))
	}
	for _, key := range top.keys { // fields v2 adds later
		if !slices.Contains(nodeLeftOut, key) && !slices.Contains(nodeV1Fields, key) && !slices.Contains(nodeAuthFields, key) {
			node.Set(key, top.values[key])
		}
	}
	for _, field := range nodeV1Fields {
		if value, ok := top.Get(field); ok {
			node.Set(field, value)
			continue
		}
		node.Set(field, orNull(old.field(field)))
	}
	for _, key := range details.keys {
		if _, set := node.Get(key); !set && !slices.Contains(nodeAuthFields, key) {
			node.Set(key, details.values[key])
		}
	}
	for _, field := range nodeAuthFields {
		switch {
		case has(top, field):
			node.Set(field, top.values[field])
		case has(details, field):
			node.Set(field, details.values[field])
		default:
			node.Set(field, orNull(old.field(field)))
		}
	}
	if kind, ok := node.Get("type"); ok {
		provider, _ := node.Get("provider")
		node.Set("type", NodeKind(kind, Display(provider)))
	}
	return WithoutPersonalData(node), nil
}

// GlobalProviders are the providers of Global Nodes, in deployment options and
// on nodes.
var GlobalProviders = []string{"chainstack_global", "chainstack_partner"}

// NodeKind is a node's type in the docs' words — global or dedicated — from
// the API's type and the node's provider: the API's shared on a Global
// provider is global. A value already in the docs' words stays, and anything
// else passes through as the API sent it, so a change on the API's side never
// breaks the CLI. null stays null.
func NodeKind(apiType any, provider string) any {
	s, ok := apiType.(string)
	if !ok {
		var raw json.RawMessage
		if raw, ok = apiType.(json.RawMessage); !ok || json.Unmarshal(raw, &s) != nil {
			return apiType
		}
	}
	if strings.EqualFold(s, "shared") && slices.Contains(GlobalProviders, provider) {
		return "global"
	}
	return apiType
}

// NodeFields are the fields every Node has, in order; each node also has its
// details' keys, between the v1 fields and the credentials.
func NodeFields() []string {
	return slices.Concat(nodeV2Fields, nodeV1Fields, nodeAuthFields)
}

// NodeV1Fields names the fields a Node takes from v1, for the notice when v1
// doesn't have a node.
func NodeV1Fields() string {
	return strings.Join(nodeV1Fields, ", ") + ", " + strings.Join(nodeAuthFields, ", ")
}

// IsPlainNodeField reports whether field is one of v2's own node fields — id,
// name, status and the like — which never hold a credential, unlike the
// details' endpoints.
func IsPlainNodeField(field string) bool {
	return slices.Contains(nodeV2Fields, field)
}

// IsNodeV1Field reports whether a Node takes field from v1: a node read
// without v1 has it null.
func IsNodeV1Field(field string) bool {
	return slices.Contains(nodeV1Fields, field) || slices.Contains(nodeAuthFields, field)
}

// MaskCredentials masks a Node's credentials, in place, before any output: a
// field named for one, at any depth and in any case; the node's own credential
// values wherever else they appear, such as the token in its endpoint URLs, and
// their URL-escaped forms; and in every URL, any password and any run of 24 or
// more letters and digits — the token of a node whose credentials v1 didn't
// send.
func MaskCredentials(node *Object) error {
	found := map[string]bool{}
	for _, key := range node.keys {
		if raw, ok := node.values[key].(json.RawMessage); ok {
			if _, err := rewriteJSON(raw, isCredential(key), func(value any, credential bool) any {
				if text := scalarText(value); credential && len(text) >= minSecretLen {
					found[text] = true
				}
				return value
			}); err != nil {
				return unreadable(err)
			}
		}
	}
	secrets := secretForms(found)
	mask := func(value any, credential bool) any {
		switch {
		case value == nil || value == "":
			return value
		case credential:
			return Mask
		}
		s, ok := value.(string)
		if !ok {
			return value
		}
		for _, secret := range secrets {
			s = strings.ReplaceAll(s, secret, Mask)
		}
		return urlPattern.ReplaceAllStringFunc(s, maskURL)
	}
	return maskObject(node, mask)
}

// maskObject masks an Object's values at any depth: JSON as the API sent it,
// Objects the CLI built from it, such as creator, and their strings.
func maskObject(obj *Object, mask func(value any, credential bool) any) error {
	for _, key := range obj.keys {
		switch value := obj.values[key].(type) {
		case json.RawMessage:
			if isNull(value) {
				continue
			}
			masked, err := rewriteJSON(value, isCredential(key), mask)
			if err != nil {
				return unreadable(err)
			}
			obj.values[key] = masked
		case *Object:
			if err := maskObject(value, mask); err != nil {
				return err
			}
		case string:
			obj.values[key] = mask(value, isCredential(key))
		}
	}
	return nil
}

// MaskURLs masks what in a string's URLs can be a credential, as
// MaskCredentials does for a Node's fields: for a node's name shown on its
// own, as in a prompt.
func MaskURLs(s string) string {
	return urlPattern.ReplaceAllStringFunc(s, maskURL)
}

func isCredential(key string) bool {
	return slices.Contains(credentialFields, strings.ToLower(key))
}

// scalarText is a string's or number's text, or "" for anything else.
func scalarText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// secretForms is each secret as is and URL-escaped, longest first, so a
// secret inside a longer one can't leave part of the longer one showing.
func secretForms(found map[string]bool) []string {
	forms := map[string]bool{}
	for secret := range found {
		forms[secret] = true
		forms[url.PathEscape(secret)] = true
		forms[url.QueryEscape(secret)] = true
	}
	out := slices.Collect(maps.Keys(forms))
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b))
	})
	return out
}

var (
	// urlPattern finds a URL in a string: a scheme, then everything up to
	// whitespace or a quote.
	urlPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+`)
	// tokenRun is minTokenLen or more letters and digits.
	tokenRun = regexp.MustCompile(fmt.Sprintf(`[A-Za-z0-9]{%d,}`, minTokenLen))
)

// maskURL masks what in a URL can be a credential: its password, and any run
// of minTokenLen or more letters and digits in the username, the path, the
// query or the fragment. The host stays as it is, so the URL still names it.
func maskURL(u string) string {
	start := strings.Index(u, "://") + len("://")
	end := len(u)
	if i := strings.IndexAny(u[start:], "/?#"); i >= 0 {
		end = start + i
	}
	host := u[start:end]
	userinfo := ""
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		userinfo, host = host[:at], host[at:]
		user, password, hasPassword := strings.Cut(userinfo, ":")
		userinfo = tokenRun.ReplaceAllString(user, Mask)
		if hasPassword {
			if password != "" {
				password = Mask
			}
			userinfo += ":" + password
		}
	}
	return u[:start] + userinfo + host + tokenRun.ReplaceAllString(u[end:], Mask)
}

// rewriteJSON rewrites every scalar in a JSON value with f — a string,
// json.Number, bool or nil — keeping key order and numbers as they were. f
// learns whether the scalar sits under a credential's field: credential, or
// a key named for one at any depth. Object keys aren't rewritten.
func rewriteJSON(raw json.RawMessage, credential bool, f func(value any, credential bool) any) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := rewriteValue(dec, &buf, credential, f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func rewriteValue(dec *json.Decoder, buf *bytes.Buffer, credential bool, f func(any, bool) any) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		value := f(tok, credential)
		if n, ok := value.(json.Number); ok {
			buf.WriteString(n.String())
			return nil
		}
		return encodeJSON(buf, value)
	}
	closing := byte(']')
	if delim == '{' {
		closing = '}'
	}
	buf.WriteByte(byte(delim))
	for i := 0; dec.More(); i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		inner := credential
		if delim == '{' {
			key, err := dec.Token()
			if err != nil {
				return fmt.Errorf("decode JSON: %w", err)
			}
			if err := encodeJSON(buf, key); err != nil {
				return err
			}
			buf.WriteByte(':')
			if name, ok := key.(string); ok && isCredential(name) {
				inner = true
			}
		}
		if err := rewriteValue(dec, buf, inner, f); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil { // the closing delimiter
		return fmt.Errorf("decode JSON: %w", err)
	}
	buf.WriteByte(closing)
	return nil
}

func valueOf(obj *Object, key string) any {
	value, ok := obj.Get(key)
	if !ok {
		return nil
	}
	return value
}

func has(obj *Object, key string) bool {
	_, ok := obj.Get(key)
	return ok
}

// orNull is a v1 value, or nil — JSON null, and "-" in a table — when v1
// didn't send it.
func orNull(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func isNull(v any) bool {
	raw, ok := v.(json.RawMessage)
	return v == nil || (ok && (len(raw) == 0 || string(bytes.TrimSpace(raw)) == "null"))
}
