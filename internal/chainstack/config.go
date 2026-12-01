package chainstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/chainstack/cli/internal/cloudapi"
)

// Config file, contexts and the environment variables that override them.
const (
	ConfigFileName   = "config.yaml"
	DefaultContext   = "cloud"
	ContextTypeCloud = "cloud"
	DefaultAPIURL    = cloudapi.DefaultAPIURL
	EnvContext       = "CHAINSTACK_CONTEXT"
	EnvAPIURL        = "CHAINSTACK_API_URL"
	EnvAPIKey        = cloudapi.EnvAPIKey

	configDirName = "chainstack"
)

// Where a context's API key came from.
const (
	KeySourceEnv  = "env"
	KeySourceFile = "file"
)

// Keys in the config file.
const (
	keyCurrentContext = "current-context"
	keyContexts       = "contexts"
	keyType           = "type"
	keyAPIURL         = "api-url"
	keyAPIKey         = "api-key"
)

// ConfigPath is $XDG_CONFIG_HOME/chainstack/config.yaml, otherwise
// ~/.config/chainstack/config.yaml — on macOS too.
func ConfigPath(getenv func(string) string) (string, error) {
	if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, configDirName, ConfigFileName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", Invalid(fmt.Sprintf("can't find the home directory for the config file: %v", err),
			"Set XDG_CONFIG_HOME.")
	}
	return filepath.Join(home, ".config", configDirName, ConfigFileName), nil
}

// Config is the config file. It keeps keys, contexts and context types this
// binary doesn't know, so an older chainstack never drops what a newer one
// wrote.
type Config struct {
	doc  map[string]any
	path string
}

// Context is the context a command talks to, with its URL and key resolved.
type Context struct {
	Name      string
	Type      string
	APIURL    string // CHAINSTACK_API_URL, otherwise the default; a cloud context stores none
	APIKey    string // CHAINSTACK_API_KEY, then the stored key; never printed
	KeySource string // KeySourceEnv, KeySourceFile, or "" when there's no key
	// IgnoredStoredKey is the context's stored key when CHAINSTACK_API_KEY
	// overrides it with a different key; never printed.
	IgnoredStoredKey string
}

// LoadConfig reads the config file; a missing file is an empty config.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is the user's own config file
	if errors.Is(err, os.ErrNotExist) {
		return &Config{doc: map[string]any{}, path: path}, nil
	}
	if err != nil {
		return nil, Invalid(fmt.Sprintf("can't read %s: %v", path, err), "Check the file's permissions.")
	}
	doc, err := parseConfig(data)
	if err != nil {
		return nil, Invalid(fmt.Sprintf("can't parse %s%s", path, yamlLine(err)),
			"Fix the file, or delete it and run `chainstack auth login`.")
	}
	return &Config{doc: doc, path: path}, nil
}

// parseConfig reads YAML into JSON-shaped maps. Numbers stay json.Number, so
// a large integer in a field this binary doesn't know survives a save.
func parseConfig(data []byte) (map[string]any, error) {
	asJSON, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(asJSON))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil { // an empty file
		doc = map[string]any{}
	}
	return doc, nil
}

// Path is the config file's location.
func (c *Config) Path() string {
	return c.path
}

// Context resolves the context that applies — --context, CHAINSTACK_CONTEXT,
// the file's current-context, then "cloud" — and its URL and key.
func (c *Config) Context(flag string, getenv func(string) string) (Context, error) {
	name := firstNonEmpty(flag, getenv(EnvContext), stringField(c.doc, keyCurrentContext), DefaultContext)
	entry, found := c.contexts()[name]
	if !found && name != DefaultContext {
		return Context{}, Invalid("unknown context, from --context, CHAINSTACK_CONTEXT or the config file's current-context",
			"Valid contexts: "+strings.Join(c.contextNames(), ", ")+".")
	}
	fields := asFields(entry)
	contextType := ContextTypeCloud
	if found {
		contextType = stringField(fields, keyType)
	}
	switch contextType {
	case ContextTypeCloud:
	case "":
		return Context{}, Invalid(fmt.Sprintf("the context in use has no type in %s", c.path),
			"Fix the file, or delete it and run `chainstack auth login`.")
	default:
		return Context{}, Invalid("the context in use has a type this version of chainstack doesn't support",
			"Upgrade chainstack by re-running its installer.")
	}

	// A cloud context's API is always the default; CHAINSTACK_API_URL points a
	// run elsewhere, for testing, without anything stored that a later run
	// could trip over. An api-url an older build stored is ignored.
	resolved := Context{Name: name, Type: contextType}
	resolved.APIURL = strings.TrimRight(firstNonEmpty(getenv(EnvAPIURL), DefaultAPIURL), "/")
	stored := stringField(fields, keyAPIKey)
	if key := strings.TrimSpace(getenv(EnvAPIKey)); key != "" {
		resolved.APIKey, resolved.KeySource = key, KeySourceEnv
		if stored != "" && stored != key {
			resolved.IgnoredStoredKey = stored
		}
	} else if stored != "" {
		resolved.APIKey, resolved.KeySource = stored, KeySourceFile
	}
	return resolved, nil
}

// SetCloudKey stores a cloud context's key, keeping any other fields it has
// but an api-url an older build stored, and makes it the current context if
// none is set.
func (c *Config) SetCloudKey(name, apiKey string) {
	contexts := c.contexts()
	fields := asFields(contexts[name])
	if fields == nil {
		fields = map[string]any{}
	}
	fields[keyType] = ContextTypeCloud
	delete(fields, keyAPIURL)
	fields[keyAPIKey] = apiKey
	contexts[name] = fields
	c.doc[keyContexts] = contexts
	if stringField(c.doc, keyCurrentContext) == "" {
		c.doc[keyCurrentContext] = name
	}
}

// RemoveKey deletes a context's stored key and reports whether there was one.
func (c *Config) RemoveKey(name string) bool {
	fields := asFields(c.contexts()[name])
	if stringField(fields, keyAPIKey) == "" {
		return false
	}
	delete(fields, keyAPIKey)
	return true
}

// Save writes the file at 0600 in a 0700 directory: to a temporary file
// first, then renamed over the old one, so a failed write never loses the
// stored key. The directory chmod is explicit because MkdirAll only sets the
// mode on creation.
func (c *Config) Save() error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return writeError(dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: 0700 is right for a user-private config directory
		return writeError(dir, err)
	}
	data, err := yaml.Marshal(c.doc)
	if err != nil {
		return writeError(c.path, err)
	}
	if err := writeAtomic(dir, c.path, data); err != nil {
		return writeError(c.path, err)
	}
	return nil
}

// writeAtomic writes data to a temporary file in dir — CreateTemp makes it
// 0600 — and renames it over path, removing the temporary file on failure.
func writeAtomic(dir, path string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ConfigFileName+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path) //nolint:gosec // G703: a temp file CreateTemp just made in the config directory
	}
	if err != nil {
		if removeErr := os.Remove(tmp.Name()); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) { //nolint:gosec // G703: same temp file
			return errors.Join(err, removeErr)
		}
		return err
	}
	return nil
}

func (c *Config) contexts() map[string]any {
	if contexts := asFields(c.doc[keyContexts]); contexts != nil {
		return contexts
	}
	return map[string]any{}
}

// contextNames lists the contexts a command can select: the file's cloud
// contexts, and "cloud", which works before any login.
func (c *Config) contextNames() []string {
	names := []string{DefaultContext}
	for name, entry := range c.contexts() {
		if stringField(asFields(entry), keyType) == ContextTypeCloud && name != DefaultContext {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func writeError(path string, err error) *Error {
	return Invalid(fmt.Sprintf("can't write %s: %v", path, err), "Check the directory's permissions.")
}

// asFields reads a YAML mapping; anything else — a malformed entry — is nil.
func asFields(v any) map[string]any {
	fields, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return fields
}

func stringField(fields map[string]any, key string) string {
	s, ok := fields[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

var yamlLinePattern = regexp.MustCompile(`yaml: (line \d+)`)

// yamlLine is where a config parse error is, as " (line 3)", or nothing. The
// decoder's own message isn't shown: it can quote the file's values, and the
// file holds the API key.
func yamlLine(err error) string {
	if m := yamlLinePattern.FindStringSubmatch(err.Error()); m != nil {
		return " (" + m[1] + ")"
	}
	return ""
}
