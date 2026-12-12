package thinking_test

import (
	"errors"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/claude"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/codex"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/gemini"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/openai"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/xai"
)

func strictLevelModel(id string, levels ...string) *registry.ModelInfo {
	return &registry.ModelInfo{ID: id, SupportConfigurationUpdate: true, Thinking: &registry.ThinkingSupport{Levels: levels}}
}

func enableStrict(t *testing.T, enabled bool) {
	t.Helper()
	thinking.SetStrictLevels(enabled)
	t.Cleanup(func() { thinking.SetStrictLevels(false) })
}

func requireStrictRejection(t *testing.T, out []byte, err error) {
	t.Helper()
	var te *thinking.ThinkingError
	if !errors.As(err, &te) || te.Code != thinking.ErrLevelNotSupported {
		t.Fatalf("expected ErrLevelNotSupported, got err=%v body=%s", err, out)
	}
	if te.StatusCode() != 400 {
		t.Fatalf("expected HTTP 400, got %d", te.StatusCode())
	}
}

func TestStrictLevelsRejectUnregisteredLevelAcrossRequestShapes(t *testing.T) {
	grok := strictLevelModel("grok-test", "low", "medium", "high", "xhigh")
	grokWholeID := strictLevelModel("grok-test(preview)", "low", "medium", "high", "xhigh")
	claude := &registry.ModelInfo{ID: "claude-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	gemini := &registry.ModelInfo{ID: "gemini-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	openaiModel := &registry.ModelInfo{ID: "gpt-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}

	tests := []struct {
		name         string
		model        string
		modelInfo    *registry.ModelInfo
		from, to     string
		body         string
		source       string
		updated      bool
		wantRejected bool
	}{
		{name: "translated gemini body rejects level", model: "gemini-test", modelInfo: gemini, from: "claude", to: "gemini",
			body: `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"max"}}}`, wantRejected: true},
		{name: "translated gemini body accepts registered level", model: "gemini-test", modelInfo: gemini, from: "claude", to: "gemini",
			body: `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`},
		{name: "responses source with normalized updates on non-responses target", model: "gpt-test", modelInfo: openaiModel, from: "openai-response", to: "openai",
			body: `{"reasoning_effort":"max"}`, source: `{"reasoning":{"effort":"max"}}`, updated: true, wantRejected: true},
		{name: "responses source with registered effort on non-responses target", model: "gpt-test", modelInfo: openaiModel, from: "openai-response", to: "openai",
			body: `{"reasoning_effort":"high"}`, source: `{"reasoning":{"effort":"high"}}`, updated: true},
		{name: "top-level effort hidden behind a valid update", model: "grok-test", modelInfo: grok, from: "openai-response", to: "xai",
			body:   `{"reasoning":{"effort":"max"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}}]}`,
			source: `{"reasoning":{"effort":"max"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}}]}`, wantRejected: true},
		{name: "earlier update hidden behind a later valid update", model: "grok-test", modelInfo: grok, from: "openai-response", to: "xai",
			body:   `{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
			source: `{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`, wantRejected: true},
		{name: "every responses effort registered", model: "grok-test", modelInfo: grok, from: "openai-response", to: "xai",
			body:   `{"reasoning":{"effort":"xhigh"},"input":[{"type":"configuration_update","reasoning":{"effort":"medium"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
			source: `{"reasoning":{"effort":"xhigh"},"input":[{"type":"configuration_update","reasoning":{"effort":"medium"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`},
		{name: "whitespace padded suffix", model: "grok-test( max )", modelInfo: grok, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"low"}}`, source: `{"reasoning":{"effort":"low"}}`, wantRejected: true},
		{name: "valid suffix with unsupported update", model: "grok-test(high)", modelInfo: grok, from: "openai-response", to: "xai",
			body:   `{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`,
			source: `{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`, wantRejected: true},
		{name: "valid suffix overrides unsupported top-level effort", model: "grok-test(high)", modelInfo: grok, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"max"}}`, source: `{"reasoning":{"effort":"max"}}`},
		{name: "unknown suffix on native responses leaves unsupported body effort", model: "grok-test(ultra)", modelInfo: grok, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"max"}}`, source: `{"reasoning":{"effort":"max"}}`, wantRejected: true},
		{name: "unknown suffix on native responses with registered body effort", model: "grok-test(ultra)", modelInfo: grok, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"low"}}`, source: `{"reasoning":{"effort":"low"}}`},
		{name: "unknown suffix on cross-family request", model: "grok-test(ultra)", modelInfo: strictLevelModelNoUpdates("grok-test", "low", "medium", "high", "xhigh"), from: "openai", to: "xai",
			body: `{"reasoning":{"effort":"low"}}`, source: `{"reasoning_effort":"low"}`, wantRejected: true},
		{name: "model id containing parentheses with unsupported body effort", model: "grok-test(preview)", modelInfo: grokWholeID, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"max"}}`, source: `{"reasoning":{"effort":"max"}}`, wantRejected: true},
		{name: "model id containing parentheses with registered body effort", model: "grok-test(preview)", modelInfo: grokWholeID, from: "openai-response", to: "xai",
			body: `{"reasoning":{"effort":"high"}}`, source: `{"reasoning":{"effort":"high"}}`},
		{name: "claude system effort directive", model: "claude-test", modelInfo: claude, from: "claude", to: "claude",
			body:   `{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`,
			source: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`, wantRejected: true},
		{name: "claude system effort directive with valid suffix", model: "claude-test(high)", modelInfo: claude, from: "claude", to: "claude",
			body:   `{"thinking":{"type":"adaptive"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`,
			source: `{"thinking":{"type":"adaptive"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`, wantRejected: true},
		{name: "claude registered system effort directive", model: "claude-test", modelInfo: claude, from: "claude", to: "claude",
			body:   `{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"system","content":[],"output_config":{"effort":"medium"}}]}`,
			source: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"system","content":[],"output_config":{"effort":"medium"}}]}`},
		{name: "claude directive checked when model cannot disable thinking", model: "claude-test", modelInfo: claude, from: "claude", to: "claude",
			body:   `{"thinking":{"type":"disabled"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`,
			source: `{"thinking":{"type":"disabled"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`, wantRejected: true},
		{name: "none and auto pass through", model: "grok-test", modelInfo: grok, from: "openai-response", to: "xai",
			body:   `{"reasoning":{"effort":"none"},"input":[{"type":"configuration_update","reasoning":{"effort":"auto"}}]}`,
			source: `{"reasoning":{"effort":"none"},"input":[{"type":"configuration_update","reasoning":{"effort":"auto"}}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enableStrict(t, true)
			sourceBody := []byte(tc.source)
			out, err := thinking.ApplyThinkingWithModelInfoAndSummary([]byte(tc.body), sourceBody, tc.model, tc.from, tc.to, tc.to, tc.modelInfo, thinking.SummaryConfig{}, tc.updated)
			if tc.wantRejected {
				requireStrictRejection(t, out, err)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func strictLevelModelNoUpdates(id string, levels ...string) *registry.ModelInfo {
	model := strictLevelModel(id, levels...)
	model.SupportConfigurationUpdate = false
	return model
}

// The Apply* helpers without a source body hand the translated provider body to strict
// validation, so the level must be read in the provider format.
func TestStrictLevelsTranslatedBodyWithoutSourceBody(t *testing.T) {
	enableStrict(t, true)
	gemini := &registry.ModelInfo{ID: "gemini-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	body := []byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"max"}}}`)
	out, err := thinking.ApplyThinkingWithModelInfo(body, nil, "gemini-test", "claude", "gemini", "gemini", gemini)
	requireStrictRejection(t, out, err)

	doc := ojson.NewDocString(string(body))
	requireStrictRejection(t, nil, thinking.ApplyThinkingWithModelInfoDoc(doc, nil, "gemini-test", "claude", "gemini", "gemini", gemini))
}

func TestStrictLevelsFlagOffKeepsClamping(t *testing.T) {
	enableStrict(t, false)
	grok := strictLevelModel("grok-test", "low", "medium", "high", "xhigh")
	body := []byte(`{"model":"grok-test","reasoning":{"effort":"max"}}`)
	out, err := thinking.ApplyThinkingWithModelInfo(body, body, "grok-test", "openai-response", "xai", "xai", grok)
	if err != nil {
		t.Fatalf("flag off must keep legacy clamping, got %v", err)
	}
	if got := ojson.GetBytes(out, "reasoning.effort").String(); got != "xhigh" {
		t.Fatalf("flag off must clamp max to xhigh, got %q in %s", got, out)
	}

	thinking.SetStrictLevels(true)
	out, err = thinking.ApplyThinkingWithModelInfo(body, body, "grok-test", "openai-response", "xai", "xai", grok)
	requireStrictRejection(t, out, err)
}

func TestStrictLevelsCodexPersistentMode(t *testing.T) {
	persistent := &registry.ModelInfo{ID: "gpt-test", SupportConfigurationUpdate: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}, Modes: []string{"ultra", "persistent"}}}
	noModes := &registry.ModelInfo{ID: "gpt-test", SupportConfigurationUpdate: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}}}
	topLevel := []byte(`{"model":"gpt-test","reasoning":{"effort":"disabled"}}`)
	update := []byte(`{"model":"gpt-test","reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`)
	enableStrict(t, true)

	out, err := thinking.ApplyThinkingWithModelInfo(topLevel, topLevel, "gpt-test", "openai-response", "codex", "codex", persistent)
	if err != nil {
		t.Fatalf("Persistent mode on a persistent-capable Codex model must pass, got %v", err)
	}
	if got := ojson.GetBytes(out, "reasoning.effort").String(); got != "disabled" {
		t.Fatalf("Persistent effort must be preserved, got %q in %s", got, out)
	}

	out, err = thinking.ApplyThinkingWithModelInfo(update, update, "gpt-test", "openai-response", "codex", "codex", persistent)
	if err != nil {
		t.Fatalf("Persistent configuration_update must pass, got %v", err)
	}
	if got := ojson.GetBytes(out, "input.0.reasoning.effort").String(); got != "disabled" {
		t.Fatalf("Persistent update must be preserved, got %q in %s", got, out)
	}

	for _, body := range [][]byte{topLevel, update} {
		out, err = thinking.ApplyThinkingWithModelInfo(body, body, "gpt-test", "openai-response", "codex", "codex", noModes)
		requireStrictRejection(t, out, err)
	}
	out, err = thinking.ApplyThinkingWithModelInfo(topLevel, topLevel, "gpt-test(high)", "openai-response", "codex", "codex", persistent)
	if err != nil {
		t.Fatalf("a valid suffix overrides the Persistent baseline, got %v", err)
	}
	out, err = thinking.ApplyThinkingWithModelInfo(topLevel, topLevel, "gpt-test", "openai-response", "xai", "xai", persistent)
	requireStrictRejection(t, out, err)
}

func TestStrictLevelsSuffixAgreesWithApply(t *testing.T) {
	enableStrict(t, true)
	grok := strictLevelModel("grok-test", "low", "medium", "high", "xhigh")
	body := []byte(`{"reasoning":{"effort":"max"}}`)

	// A padded, recognized suffix replaces the body baseline on native Responses.
	out, err := thinking.ApplyThinkingWithModelInfo(body, body, "grok-test( high )", "openai-response", "xai", "xai", grok)
	if err != nil {
		t.Fatalf("padded suffix must pass, got %v", err)
	}
	if got := ojson.GetBytes(out, "reasoning.effort").String(); got != "high" {
		t.Fatalf("padded suffix must override the body effort, got %q in %s", got, out)
	}
	out, err = thinking.ApplyThinkingWithModelInfo(body, body, "grok-test(high)", "openai-response", "xai", "xai", grok)
	if err != nil || ojson.GetBytes(out, "reasoning.effort").String() != "high" {
		t.Fatalf("unpadded suffix contrast failed: %v %s", err, out)
	}

	// A custom level used as a suffix is not applied on native Responses, so the body is still checked.
	turbo := strictLevelModel("grok-test", "low", "medium", "high", "turbo")
	out, err = thinking.ApplyThinkingWithModelInfo(body, body, "grok-test(turbo)", "openai-response", "xai", "xai", turbo)
	requireStrictRejection(t, out, err)

	// A padded numeric suffix is a budget on a non-native route, not the level "8192".
	plain := strictLevelModelNoUpdates("grok-test", "low", "medium", "high", "xhigh")
	plainBody := []byte(`{"reasoning_effort":"high"}`)
	if _, err = thinking.ApplyThinkingWithModelInfo(plainBody, plainBody, "grok-test( 8192 )", "openai", "xai", "xai", plain); err != nil {
		t.Fatalf("padded numeric suffix must behave like the unpadded one, got %v", err)
	}
	if _, err = thinking.ApplyThinkingWithModelInfo(plainBody, plainBody, "grok-test(8192)", "openai", "xai", "xai", plain); err != nil {
		t.Fatalf("unpadded numeric suffix contrast failed: %v", err)
	}
}

func TestStrictLevelsValidatesOnlyWhatApplySends(t *testing.T) {
	grok := strictLevelModel("grok-test", "low", "medium", "high", "xhigh")
	noUpdates := strictLevelModelNoUpdates("grok-test", "low", "medium", "high", "xhigh")
	openaiModel := &registry.ModelInfo{ID: "gpt-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	claudeModel := &registry.ModelInfo{ID: "claude-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}, ZeroAllowed: true}}
	geminiModel := &registry.ModelInfo{ID: "gemini-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	staleMax := `{"reasoning":{"effort":"max"}}`
	updateMax := `{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`
	directiveMax := `{"thinking":{"type":"adaptive"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`
	disabledDirectiveMax := `{"thinking":{"type":"disabled"},"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]}`

	tests := []struct {
		name      string
		model     string
		info      *registry.ModelInfo
		from, to  string
		body, src string
		updated   bool
		reject    bool
	}{
		// Updates stripped by the target are not validated.
		{"suffix overrides stripped update", "grok-test(high)", noUpdates, "openai-response", "xai", updateMax, updateMax, false, false},
		{"suffix overrides discarded update on non-responses target", "gpt-test(high)", openaiModel, "openai-response", "openai", `{}`, updateMax, false, false},
		{"stripped update collapses to the last effort only", "grok-test", noUpdates, "openai-response", "xai",
			`{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
			`{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`, false, false},
		{"stripped update with unsupported last effort", "grok-test", noUpdates, "openai-response", "xai", updateMax, updateMax, false, true},
		// Claude directives only matter for Claude to Claude and active thinking.
		{"directive dropped for non-claude target", "gemini-test(high)", geminiModel, "claude", "gemini", `{}`, directiveMax, false, false},
		{"disabled body, suffix re-enables thinking", "claude-test(high)", claudeModel, "claude", "claude", disabledDirectiveMax, disabledDirectiveMax, false, true},
		{"suffix none turns directives off", "claude-test(none)", claudeModel, "claude", "claude", directiveMax, directiveMax, false, false},
		{"disabled body without suffix ignores directives", "claude-test", claudeModel, "claude", "claude", disabledDirectiveMax, disabledDirectiveMax, false, false},
		// A normalized doc is authoritative over the stale source body.
		{"stale source hides unsupported doc effort", "gpt-test", openaiModel, "openai-response", "openai", `{"reasoning_effort":"max"}`, `{"reasoning":{"effort":"low"}}`, true, true},
		{"stale unsupported source with valid doc", "gpt-test", openaiModel, "openai-response", "openai", `{"reasoning_effort":"high"}`, staleMax, true, false},
		{"stale source hides doc update on xai", "grok-test", grok, "openai-response", "xai",
			`{"input":[{"type":"configuration_update","reasoning":{"effort":"max"}},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`, `{"reasoning":{"effort":"low"}}`, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enableStrict(t, true)
			out, err := thinking.ApplyThinkingWithModelInfoAndSummary([]byte(tc.body), []byte(tc.src), tc.model, tc.from, tc.to, tc.to, tc.info, thinking.SummaryConfig{}, tc.updated)
			if tc.reject {
				requireStrictRejection(t, out, err)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestStrictLevelsClaudeDirectiveGatingFollowsApply(t *testing.T) {
	zero := &registry.ModelInfo{ID: "claude-zero", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}, ZeroAllowed: true}}
	adaptiveOnly := &registry.ModelInfo{ID: "claude-adaptive", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	directive := `"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}}]`
	tests := []struct {
		name   string
		info   *registry.ModelInfo
		body   string
		reject bool
	}{
		{"zero budget disables thinking", zero, `{"thinking":{"type":"enabled","budget_tokens":0},` + directive + `}`, false},
		{"effort none disables thinking", zero, `{"thinking":{"type":"adaptive"},"output_config":{"effort":"none"},` + directive + `}`, false},
		{"effort none cannot disable adaptive-only model", adaptiveOnly, `{"thinking":{"type":"adaptive"},"output_config":{"effort":"none"},` + directive + `}`, true},
		{"explicit disabled on zero-allowed model", zero, `{"thinking":{"type":"disabled"},` + directive + `}`, false},
		{"missing thinking leaves directive active", zero, `{` + directive + `}`, true},
		{"null thinking leaves directive active", zero, `{"thinking":null,` + directive + `}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enableStrict(t, true)
			body := []byte(tc.body)
			out, err := thinking.ApplyThinkingWithModelInfo(body, body, tc.info.ID, "claude", "claude", "claude", tc.info)
			if tc.reject {
				requireStrictRejection(t, out, err)
			} else if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestStrictLevelsTranslatedBodyUsesProviderFormatFirst(t *testing.T) {
	enableStrict(t, true)
	kimi := &registry.ModelInfo{ID: "kimi-test", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}
	body := []byte(`{"thinking":{"type":"enabled","effort":"max"}}`)
	out, err := thinking.ApplyThinkingWithModelInfo(body, nil, "kimi-test", "claude", "kimi", "kimi", kimi)
	requireStrictRejection(t, out, err)
	ok := []byte(`{"thinking":{"type":"enabled","effort":"high"}}`)
	if _, err = thinking.ApplyThinkingWithModelInfo(ok, nil, "kimi-test", "claude", "kimi", "kimi", kimi); err != nil {
		t.Fatalf("registered effort must pass, got %v", err)
	}
}

func TestStrictLevelsUserDefinedModelIgnoresCustomSuffixLevel(t *testing.T) {
	enableStrict(t, true)
	custom := &registry.ModelInfo{ID: "my-model", UserDefined: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high", "turbo"}}}
	max := []byte(`{"reasoning_effort":"max"}`)
	low := []byte(`{"reasoning_effort":"low"}`)
	out, err := thinking.ApplyThinkingWithModelInfo(max, max, "my-model(turbo)", "openai", "openai", "openai", custom)
	requireStrictRejection(t, out, err)
	if _, err = thinking.ApplyThinkingWithModelInfo(low, low, "my-model(ultra)", "openai", "openai", "openai", custom); err != nil {
		t.Fatalf("unregistered suffix is ignored for user-defined models, got %v", err)
	}
}
