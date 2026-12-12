package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestIsV8ConfigLayout_ForkRootsRemainLegacy(t *testing.T) {
	raw := `provider-allowed-api-keys:
  claude: []
strict-thinking-levels: true
typesafe:
  api-key: typesafe-key
fish-audio:
  api-key: fish-key
`
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if IsV8ConfigLayout(doc.Content[0]) {
		t.Fatal("fork-only roots must not classify a legacy document as v8")
	}
}

func TestLegacyForkRootsSurviveSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `port: 8317
provider-allowed-api-keys:
  claude: []
strict-thinking-levels: true
typesafe:
  api-key: typesafe-key
  base-url: https://typesafe.example
fish-audio:
  api-key: fish-key
  base-url: https://fish.example
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfigBytes([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err = SaveConfigPreserveComments(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(saved, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	if yamlPath(root, "port") == nil || yamlPath(root, "server") != nil {
		t.Fatalf("legacy layout was migrated during save:\n%s", saved)
	}
	for _, path := range []string{"provider-allowed-api-keys.claude", "strict-thinking-levels", "typesafe.api-key", "fish-audio.api-key"} {
		if yamlPath(root, path) == nil {
			t.Fatalf("saved legacy config lost %q:\n%s", path, saved)
		}
	}
}

func TestSaveConfigPreserveComments_PreservesClosedProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("port: 8317\nprovider-allowed-api-keys: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Port: 8317, ProviderAllowedAPIKeys: map[string][]string{"claude": {}}}
	if err := SaveConfigPreserveComments(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(saved, &doc); err != nil {
		t.Fatal(err)
	}
	provider := yamlPath(doc.Content[0], "provider-allowed-api-keys.claude")
	if provider == nil || provider.Kind != yaml.SequenceNode || len(provider.Content) != 0 {
		t.Fatalf("closed provider was not saved as an empty list:\n%s", saved)
	}
	reloaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if keys, ok := reloaded.ProviderAllowedAPIKeys["claude"]; !ok || !slices.Equal(keys, []string{}) {
		t.Fatalf("reloaded provider restriction = %#v, want claude: []", reloaded.ProviderAllowedAPIKeys)
	}
}

func TestSaveConfigPreserveComments_RemovesDeletedProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `port: 8317
provider-allowed-api-keys:
  claude:
    - owner-key
  gemini:
    - gemini-key
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfigBytes(rawBytes)
	if err != nil {
		t.Fatal(err)
	}
	delete(cfg.ProviderAllowedAPIKeys, "claude")
	if err = SaveConfigPreserveComments(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(saved, &doc); err != nil {
		t.Fatal(err)
	}
	if yamlPath(doc.Content[0], "provider-allowed-api-keys.claude") != nil {
		t.Fatalf("deleted provider remains in saved config:\n%s", saved)
	}
	if yamlPath(doc.Content[0], "provider-allowed-api-keys.gemini") == nil {
		t.Fatalf("unchanged provider was removed from saved config:\n%s", saved)
	}
}

func TestSaveConfigPreserveComments_ProviderBlockCommentsSurvive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `port: 8317
provider-allowed-api-keys: # restrictions
  # Keep this provider restriction documented.
  claude:
    - owner-key
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfigBytes(rawBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err = SaveConfigPreserveComments(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"# restrictions", "# Keep this provider restriction documented."} {
		if !strings.Contains(string(saved), marker) {
			t.Fatalf("saved config lost comment %q:\n%s", marker, saved)
		}
	}
}
