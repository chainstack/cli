package chainstack

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The kinds of creator a resource can have.
const (
	CreatorAPIKey  = "api_key" // made with an API key: the CLI, a script, the MCP server
	CreatorConsole = "console" // made by a person in the console
	CreatorUnknown = "unknown" // the API records no creator, or one the CLI can't read
)

// CreatorOf is the creator the CLI shows: who made a resource, without the
// person's email or name the API sends. It keeps the creator's id, its kind,
// and for an API key the key's name. Anything that isn't a creator object
// becomes null, so a change on the API's side can't leak personal data. A
// value it already made is returned as it is.
func CreatorOf(v any) any {
	if obj, ok := v.(*Object); ok {
		return obj
	}
	raw, ok := v.(json.RawMessage)
	if !ok || isNull(raw) {
		return nil
	}
	var c struct {
		ID        json.RawMessage `json:"id"`
		Email     string          `json:"email"`
		FirstName string          `json:"first_name"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	creator := NewObject().Set("id", orNull(c.ID))
	email := strings.ToLower(strings.TrimSpace(c.Email))
	switch {
	case strings.HasSuffix(email, APIUserDomain):
		creator.Set("kind", CreatorAPIKey)
		if name := strings.TrimSpace(c.FirstName); name != "" {
			creator.Set("api_key", name)
		}
	case email != "":
		creator.Set("kind", CreatorConsole)
	default:
		creator.Set("kind", CreatorUnknown)
	}
	return creator
}

// WithoutPersonalData replaces an API object's creator with CreatorOf's, in
// place, and returns the object.
func WithoutPersonalData(obj *Object) *Object {
	if v, ok := obj.Get("creator"); ok {
		obj.Set("creator", CreatorOf(v))
	}
	return obj
}

// CreatorText shows who created a resource in a table: an API key by its
// name, as the console lists it, and a person as "console".
func CreatorText(v any) string {
	creator, ok := CreatorOf(v).(*Object)
	if !ok {
		return Display(nil)
	}
	kind, _ := creator.Get("kind")
	if kind == CreatorAPIKey {
		if name, named := creator.Get("api_key"); named {
			return fmt.Sprintf("API key %q", name)
		}
		return "API key"
	}
	return Display(kind)
}
