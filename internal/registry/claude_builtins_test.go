package registry

import (
	"reflect"
	"testing"
)

func TestClaudeBuiltinMythos52IsInStaticCatalogAndLookup(t *testing.T) {
	want := claudeBuiltinMythos52ModelInfo()

	for _, got := range []*ModelInfo{
		LookupStaticModelInfo(want.ID),
		LookupStaticModelInfoByChannel(want.ID, "claude"),
		findStaticModel(GetStaticModelDefinitionsByChannel("claude"), want.ID),
		findStaticModel(GetClaudeModels(), want.ID),
	} {
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("claude-mythos-5-2 = %+v, want %+v", got, want)
		}
	}
	if want.Thinking == nil || len(want.Thinking.Levels) == 0 || want.ContextLength != 1000000 || want.MaxCompletionTokens != 128000 {
		t.Fatalf("builtin metadata incomplete: %+v", want)
	}

	// A family variant resolves to the builtin through the Claude family fallback.
	if got := LookupStaticModelInfo(want.ID + "[1m]"); got == nil || got.ID != want.ID {
		t.Fatalf("lookup of variant = %+v, want %s", got, want.ID)
	}
}

func TestWithClaudeBuiltinsKeepsExistingModelsAndDeduplicates(t *testing.T) {
	existing := &ModelInfo{ID: "claude-opus-4-1", Type: "claude"}
	stale := &ModelInfo{ID: "Claude-Mythos-5-2", Type: "claude", ContextLength: 1}

	got := WithClaudeBuiltins([]*ModelInfo{existing, stale})
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (no duplicate mythos): %+v", len(got), got)
	}
	if got[0].ID != existing.ID {
		t.Fatalf("existing model lost or reordered: %+v", got[0])
	}
	if !reflect.DeepEqual(got[1], claudeBuiltinMythos52ModelInfo()) {
		t.Fatalf("builtin did not replace upstream entry: %+v", got[1])
	}

	catalog := getModels().Claude
	static := GetStaticModelDefinitionsByChannel("claude")
	for _, m := range catalog {
		if m.ID == claudeBuiltinMythos52ModelInfo().ID {
			continue
		}
		if !reflect.DeepEqual(findStaticModel(static, m.ID), m) {
			t.Fatalf("catalog model %s changed in static channel", m.ID)
		}
	}
}
