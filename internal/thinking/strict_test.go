package thinking

import (
	"errors"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func strictTestModel() *registry.ModelInfo {
	return &registry.ModelInfo{ID: "grok-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh"}}}
}

func TestEnforceStrictLevelsRejectsUnregisteredLevel(t *testing.T) {
	body := []byte(`{"model":"grok-test","reasoning":{"effort":"max"}}`)
	cfg := extractCodexUsageConfig(body)
	err := enforceStrictLevels(body, strictTestModel(), "grok-test", "grok-test", "openai-response", "xai", false, SuffixResult{}, cfg)
	var te *ThinkingError
	if !errors.As(err, &te) || te.Code != ErrLevelNotSupported {
		t.Fatalf("expected ErrLevelNotSupported, got %v", err)
	}
	if te.StatusCode() != 400 {
		t.Fatalf("expected HTTP 400, got %d", te.StatusCode())
	}
}

func TestEnforceStrictLevelsAllowsRegisteredAndSpecialLevels(t *testing.T) {
	for _, effort := range []string{"xhigh", "low", "none", "auto"} {
		body := []byte(`{"model":"grok-test","reasoning":{"effort":"` + effort + `"}}`)
		if err := enforceStrictLevels(body, strictTestModel(), "grok-test", "grok-test", "openai-response", "xai", false, SuffixResult{}, extractCodexUsageConfig(body)); err != nil {
			t.Fatalf("effort %s: unexpected error %v", effort, err)
		}
	}
}

func TestEnforceStrictLevelsChatCompletionsAndUnknownModel(t *testing.T) {
	body := []byte(`{"model":"grok-test","reasoning_effort":"minimal"}`)
	if err := enforceStrictLevels(body, strictTestModel(), "grok-test", "grok-test", "openai", "xai", false, SuffixResult{}, ThinkingConfig{}); err == nil {
		t.Fatal("expected chat-completions minimal to be rejected")
	}
	if err := enforceStrictLevels(body, &registry.ModelInfo{ID: "no-levels"}, "no-levels", "no-levels", "openai", "openai", false, SuffixResult{}, ThinkingConfig{}); err != nil {
		t.Fatalf("model without registered levels must pass: %v", err)
	}
}
