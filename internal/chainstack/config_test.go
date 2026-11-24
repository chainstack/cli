package chainstack_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chainstack/cli/internal/chainstack"
)

func envOf(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chainstack", chainstack.ConfigFileName)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestConfigPath(t *testing.T) {
	xdg := t.TempDir()
	path, err := chainstack.ConfigPath(envOf(map[string]string{"XDG_CONFIG_HOME": xdg}))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(xdg, "chainstack", "config.yaml"), path)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows reads the home directory from USERPROFILE
	path, err = chainstack.ConfigPath(envOf(nil))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".config", "chainstack", "config.yaml"), path)
}

const twoContexts = `current-context: work
contexts:
  cloud:
    type: cloud
    api-key: file.key
  work:
    type: cloud
    api-url: https://api.dev.example.com/
    api-key: work.key
  lab:
    type: self-hosted
    future-field: x
`

func TestContext_Resolution(t *testing.T) {
	cfg, err := chainstack.LoadConfig(writeConfig(t, twoContexts))
	require.NoError(t, err)

	cases := []struct {
		name       string
		flag       string
		env        map[string]string
		wantName   string
		wantURL    string
		wantKey    string
		wantSource string
	}{
		{"current-context from the file; a stored api-url is ignored", "", nil, "work", chainstack.DefaultAPIURL, "work.key", "file"},
		{"CHAINSTACK_CONTEXT beats the file", "", map[string]string{"CHAINSTACK_CONTEXT": "cloud"}, "cloud", chainstack.DefaultAPIURL, "file.key", "file"},
		{"--context beats CHAINSTACK_CONTEXT", "work", map[string]string{"CHAINSTACK_CONTEXT": "cloud"}, "work", chainstack.DefaultAPIURL, "work.key", "file"},
		{"env URL and key beat the file", "", map[string]string{"CHAINSTACK_API_URL": "http://localhost:8000", "CHAINSTACK_API_KEY": "env.key"}, "work", "http://localhost:8000", "env.key", "env"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cfg.Context(tc.flag, envOf(tc.env))
			require.NoError(t, err)
			assert.Equal(t, tc.wantName, got.Name)
			assert.Equal(t, tc.wantURL, got.APIURL)
			assert.Equal(t, tc.wantKey, got.APIKey)
			assert.Equal(t, tc.wantSource, got.KeySource)
		})
	}
}

func TestContext_IgnoredStoredKey(t *testing.T) {
	cfg, err := chainstack.LoadConfig(writeConfig(t, twoContexts))
	require.NoError(t, err)

	overridden, err := cfg.Context("", envOf(map[string]string{"CHAINSTACK_API_KEY": "env.key"}))
	require.NoError(t, err)
	assert.Equal(t, "work.key", overridden.IgnoredStoredKey, "the env key overrides a different stored key")

	same, err := cfg.Context("", envOf(map[string]string{"CHAINSTACK_API_KEY": "work.key"}))
	require.NoError(t, err)
	assert.Empty(t, same.IgnoredStoredKey, "the same key in both places overrides nothing")

	fromFile, err := cfg.Context("", envOf(nil))
	require.NoError(t, err)
	assert.Empty(t, fromFile.IgnoredStoredKey)
}

func TestContext_CloudWorksWithoutAFile(t *testing.T) {
	cfg, err := chainstack.LoadConfig(filepath.Join(t.TempDir(), "missing.yaml"))
	require.NoError(t, err)

	got, err := cfg.Context("", envOf(nil))

	require.NoError(t, err)
	assert.Equal(t, "cloud", got.Name)
	assert.Equal(t, chainstack.DefaultAPIURL, got.APIURL)
	assert.Empty(t, got.APIKey)
	assert.Empty(t, got.KeySource)
}

func TestContext_Errors(t *testing.T) {
	cfg, err := chainstack.LoadConfig(writeConfig(t, twoContexts+"  broken:\n    api-key: k\n"))
	require.NoError(t, err)

	cases := []struct {
		name     string
		context  string
		wantHint string
	}{
		{"unknown name lists the valid ones", "prod", "Valid contexts: cloud, work."},
		{"a type this binary doesn't know asks for an upgrade", "lab", "Upgrade chainstack"},
		{"a context with no type", "broken", "Fix the file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cfg.Context(tc.context, envOf(nil))
			var e *chainstack.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, chainstack.ExitInvalid, e.Exit)
			assert.Equal(t, chainstack.CodeInvalid, e.Code)
			assert.Contains(t, e.Hint, tc.wantHint)
		})
	}
}

func TestSave_KeepsUnknownContextsAndSetsModes(t *testing.T) {
	// Given a file with a context type this binary doesn't know
	path := writeConfig(t, "contexts:\n  lab:\n    type: self-hosted\n    future-field: x\n")
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o755)) // loosened on purpose, to see Save tighten it
	cfg, err := chainstack.LoadConfig(path)
	require.NoError(t, err)

	// When a cloud key is stored and saved
	cfg.SetCloudKey("cloud", "abc.secret")
	require.NoError(t, cfg.Save())

	// Then the unknown context survives, the new one is current, and modes are private
	reloaded, err := chainstack.LoadConfig(path)
	require.NoError(t, err)
	got, err := reloaded.Context("", envOf(nil))
	require.NoError(t, err)
	assert.Equal(t, "cloud", got.Name)
	assert.Equal(t, "abc.secret", got.APIKey)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "future-field: x")
	assertMode(t, path, 0o600)
	assertMode(t, filepath.Dir(path), 0o700)
}

func TestSave_KeepsLargeIntegersAndLeavesNoTempFile(t *testing.T) {
	// Given integers past float64's exact range, in fields this binary doesn't know
	path := writeConfig(t, "big: 9007199254740993\ncontexts:\n  lab:\n    type: self-hosted\n    port: 9007199254740993\n")
	cfg, err := chainstack.LoadConfig(path)
	require.NoError(t, err)

	// When the file is saved
	cfg.SetCloudKey("cloud", "abc.secret")
	require.NoError(t, cfg.Save())

	// Then the integers are unchanged and only the config file is left
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "big: 9007199254740993")
	assert.Contains(t, string(data), "port: 9007199254740993")
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, chainstack.ConfigFileName, entries[0].Name())
}

func TestRemoveKey(t *testing.T) {
	cfg, err := chainstack.LoadConfig(writeConfig(t, twoContexts))
	require.NoError(t, err)

	assert.True(t, cfg.RemoveKey("work"))
	assert.False(t, cfg.RemoveKey("work"), "a second removal finds nothing")
	assert.False(t, cfg.RemoveKey("missing"))

	got, err := cfg.Context("work", envOf(nil))
	require.NoError(t, err)
	assert.Empty(t, got.APIKey)
	assert.Equal(t, chainstack.DefaultAPIURL, got.APIURL, "a cloud context's URL is the default")
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return // no Unix permission bits: Go reports 0666 for any writable file
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want, info.Mode().Perm())
}
