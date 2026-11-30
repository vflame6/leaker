package runner

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vflame6/leaker/runner/sources"
	"gopkg.in/yaml.v3"
)

func TestCreateProviderConfigYAML_CreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-config.yaml")

	if err := createProviderConfigYAML(path); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("could not read created config: %v", err)
	}
	if len(data) == 0 {
		t.Error("expected non-empty config file")
	}
}

func TestCreateProviderConfigYAML_CreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "dir", "provider-config.yaml")

	if err := createProviderConfigYAML(path); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("expected config file to exist after creating parent dirs")
	}
}

func TestCreateProviderConfigYAML_ContainsSourcesNeedingKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "provider-config.yaml")

	if err := createProviderConfigYAML(path); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(path)
	content := string(data)

	// The YAML should name at least one of the sources that take a key.
	foundAny := false
	for _, source := range AllSources {
		if source.UsesKey() {
			if strings.Contains(content, strings.ToLower(source.Name())) {
				foundAny = true
				break
			}
		}
	}
	if !foundAny {
		t.Errorf("expected at least one key-requiring source in config YAML, got:\n%s", content)
	}
}

func writeProviderConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "provider-config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// keyedSource is a fake source that keeps the keys it is given.
type keyedSource struct {
	fakeSource
	keys []string
}

func (k *keyedSource) UsesKey() bool            { return true }
func (k *keyedSource) AddApiKeys(keys []string) { k.keys = keys }
func (k *keyedSource) HasKeys() bool            { return len(k.keys) > 0 }

func TestLoadProviderKeys_GivesKeysToTheRunnersSources(t *testing.T) {
	data, _ := yaml.Marshal(map[string][]string{"keyed": {" fakekey123 ", "", "  "}})
	path := writeProviderConfig(t, string(data))

	keyed, other := &keyedSource{fakeSource: fakeSource{name: "Keyed"}}, &keyedSource{fakeSource: fakeSource{name: "other"}}
	if err := loadProviderKeys(path, []sources.Source{keyed, other}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(keyed.keys, []string{"fakekey123"}) {
		t.Errorf("keyed got keys %q, want [fakekey123]: trimmed, without the blank placeholders", keyed.keys)
	}
	if other.HasKeys() {
		t.Errorf("other got keys %q, want none", other.keys)
	}
}

// TestLoadProviderKeys_LeavesAllSourcesKeyFree: keys go to the runner's own
// sources, never to the global list used for listing and the config template.
func TestLoadProviderKeys_LeavesAllSourcesKeyFree(t *testing.T) {
	keys := map[string][]string{}
	for _, s := range AllSources {
		keys[strings.ToLower(s.Name())] = []string{"fakekey123"}
	}
	data, _ := yaml.Marshal(keys)
	if err := loadProviderKeys(writeProviderConfig(t, string(data)), NewSources()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, s := range AllSources {
		if s.HasKeys() {
			t.Errorf("global AllSources must stay key-free, %s has keys", s.Name())
		}
	}
}

func TestLoadProviderKeys_EmptyFileIsFine(t *testing.T) {
	if err := loadProviderKeys(writeProviderConfig(t, ""), NewSources()); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadProviderKeys_MissingFile(t *testing.T) {
	if err := loadProviderKeys("/nonexistent/path/config.yaml", NewSources()); err == nil {
		t.Error("expected error for missing config file")
	}
}

func TestLoadProviderKeys_MalformedYAML(t *testing.T) {
	if err := loadProviderKeys(writeProviderConfig(t, "not: valid: yaml: [unclosed"), NewSources()); err == nil {
		t.Error("expected error for malformed YAML")
	}
}

// TestNewRunner_ProviderConfigProblemsAreConfigErrors: a -p file that is
// missing or unreadable stops the run instead of silently using no keys.
func TestNewRunner_ProviderConfigProblemsAreConfigErrors(t *testing.T) {
	captureLogs(t)
	for name, path := range map[string]string{
		"missing":   filepath.Join(t.TempDir(), "nope.yaml"),
		"malformed": writeProviderConfig(t, "not: valid: yaml: [unclosed"),
	} {
		_, err := NewRunner(&Options{ProviderConfig: path, Sources: []string{"local"}, NoWriteDB: true, DBPath: filepath.Join(t.TempDir(), "x.db")})
		var cfgErr *ConfigError
		if !errors.As(err, &cfgErr) {
			t.Errorf("%s config: err = %v, want *ConfigError", name, err)
		}
	}
}

// TestNewRunner_BlankKeyIsNoKey: a placeholder empty key does not make a
// source runnable.
func TestNewRunner_BlankKeyIsNoKey(t *testing.T) {
	captureLogs(t)
	name := sourceNeedingKey(t)
	config := writeProviderConfig(t, name+": ['', '   ']\n")
	_, err := NewRunner(&Options{ProviderConfig: config, Sources: []string{name}, NoWriteDB: true,
		DBPath: filepath.Join(t.TempDir(), "x.db")})
	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), name) {
		t.Fatalf("err = %v, want a *ConfigError naming %s", err, name)
	}
}

// sourceNeedingKey names a source that cannot run without an API key. Tests
// pick it by what it needs, never by name, and run no search with it.
func sourceNeedingKey(t *testing.T) string {
	t.Helper()
	for _, s := range NewSources() {
		if s.NeedsKey() {
			return s.Name()
		}
	}
	t.Skip("no source needs an API key")
	return ""
}
