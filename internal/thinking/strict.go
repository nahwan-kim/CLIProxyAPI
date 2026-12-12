package thinking

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// strictLevels makes the proxy reject reasoning levels that the target model's
// registered thinking levels do not list, instead of clamping or passing them through.
var strictLevels atomic.Bool

// SetStrictLevels toggles strict reasoning-level enforcement (config: strict-thinking-levels).
func SetStrictLevels(enabled bool) { strictLevels.Store(enabled) }

// StrictLevelsEnabled reports whether strict reasoning-level enforcement is on.
func StrictLevelsEnabled() bool { return strictLevels.Load() }

// enforceStrictLevels returns an ErrLevelNotSupported ThinkingError (HTTP 400) when the
// request asks for an explicit reasoning level the model does not register. request is the
// client source body when available, else the translated body. Models without registered
// levels, and the none/auto selectors, are left to normal handling. requestIsTarget
// reports that request is the translated body in providerFormat, not the client body.
func enforceStrictLevels(request []byte, modelInfo *registry.ModelInfo, baseModel, model, fromFormat, providerFormat string, requestIsTarget bool, suffix SuffixResult, sourceConfig ThinkingConfig) error {
	if modelInfo == nil || modelInfo.Thinking == nil || len(modelInfo.Thinking.Levels) == 0 {
		return nil
	}
	type strictCandidate struct {
		config     ThinkingConfig
		fromSuffix bool
	}
	var candidates []strictCandidate

	nativeResponses := (providerFormat == "codex" || providerFormat == "xai") && isResponsesFormat(fromFormat) && modelInfo.SupportConfigurationUpdate
	trimmedSuffix := strings.TrimSpace(suffix.RawSuffix)
	suffixConfig := ThinkingConfig{}
	if suffix.HasSuffix {
		suffixConfig = parseSuffixToConfig(trimmedSuffix, providerFormat, baseModel)
		if !hasThinkingConfig(suffixConfig) && !nativeResponses && !IsUserDefinedModel(modelInfo) && trimmedSuffix != "" && !strings.EqualFold(strings.TrimSpace(modelInfo.ID), strings.TrimSpace(model)) {
			// Match apply.go's custom-level suffix fallback. A full model ID that
			// contains parentheses is not treated as a suffix override.
			suffixConfig = ThinkingConfig{Mode: ModeLevel, Level: ThinkingLevel(trimmedSuffix)}
		}
		if hasThinkingConfig(suffixConfig) {
			candidates = append(candidates, strictCandidate{config: suffixConfig, fromSuffix: true})
		}
	}

	// Validate exactly what applyThinkingDocCore will send. A recognized suffix
	// replaces the request-level baseline. Native Responses keeps every
	// configuration_update item (validated one by one) next to the baseline;
	// other targets collapse the request to a single effective effort.
	if nativeResponses {
		if !hasThinkingConfig(suffixConfig) {
			candidates = append(candidates, strictCandidate{config: extractCodexConfig(request)})
		}
		for _, config := range extractConfigurationUpdateConfigs(request) {
			candidates = append(candidates, strictCandidate{config: config})
		}
	} else if !hasThinkingConfig(suffixConfig) {
		config := sourceConfig
		primary, secondary := fromFormat, providerFormat
		if requestIsTarget {
			primary, secondary = providerFormat, fromFormat
		}
		if !hasThinkingConfig(config) {
			config = extractSourceThinkingConfig(request, primary)
		}
		if !hasThinkingConfig(config) && secondary != primary {
			config = extractSourceThinkingConfig(request, secondary)
		}
		candidates = append(candidates, strictCandidate{config: config})
	}
	// Claude effort directives stay in messages[] only when Claude is both the
	// source and the target, and they are inactive while thinking is off.
	if fromFormat == "claude" && providerFormat == "claude" {
		// Mirror ValidateConfig: ModeNone only disables a Claude model that allows
		// zero, has no discrete level to fall back to, or is user defined.
		_, hasLowest := lowestSupportedLevel(modelInfo.Thinking.Levels)
		canDisable := modelInfo.Thinking.ZeroAllowed || modelInfo.UserDefined || !hasLowest
		thinkingOff := false
		switch {
		case hasThinkingConfig(suffixConfig):
			thinkingOff = suffixConfig.Mode == ModeNone && canDisable
		case suffix.HasSuffix:
			thinkingOff = claudeThinkingDisabledByBody(request)
		default:
			// A missing or null thinking object leaves the request untouched.
			if node := ojson.GetBytesNoCopy(request, "thinking"); node.Exists() && node.Type != ojson.Null {
				if bodyConfig := extractClaudeConfig(request); hasThinkingConfig(bodyConfig) {
					thinkingOff = bodyConfig.Mode == ModeNone && canDisable
				} else {
					thinkingOff = claudeThinkingDisabledByBody(request)
				}
			}
		}
		if !thinkingOff {
			for _, config := range extractClaudeDirectiveConfigs(request) {
				candidates = append(candidates, strictCandidate{config: config})
			}
		}
	}
	for _, candidate := range candidates {
		config := candidate.config
		if config.Mode != ModeLevel {
			continue
		}
		level := strings.ToLower(strings.TrimSpace(string(config.Level)))
		if level == "" || level == string(LevelAuto) || level == string(LevelNone) {
			continue
		}
		// Codex sends Persistent mode as "disabled"; ValidateConfig accepts it the same way.
		if level == "disabled" && !candidate.fromSuffix && isResponsesFormat(fromFormat) && providerFormat == "codex" && HasLevel(modelInfo.Thinking.Modes, "persistent") {
			continue
		}
		if !isLevelSupported(level, modelInfo.Thinking.Levels) {
			model := modelInfo.ID
			if model == "" {
				model = baseModel
			}
			message := fmt.Sprintf("reasoning effort %q is not supported by model %s; supported: %s", level, model, strings.Join(normalizeLevels(modelInfo.Thinking.Levels), ", "))
			return NewThinkingErrorWithModel(ErrLevelNotSupported, message, model)
		}
	}
	return nil
}

func extractConfigurationUpdateConfigs(body []byte) []ThinkingConfig {
	if len(body) == 0 || !ojson.ValidBytes(body) {
		return nil
	}
	input := ojson.GetBytesNoCopy(body, "input")
	if !input.IsArray() {
		return nil
	}
	var configs []ThinkingConfig
	input.ForEach(func(_, item ojson.Result) bool {
		if item.Get("type").String() != "configuration_update" {
			return true
		}
		effort := item.Get("reasoning.effort")
		if effort.Type == ojson.String {
			if config := thinkingConfigFromLevelString(effort.String()); hasThinkingConfig(config) {
				configs = append(configs, config)
			}
		}
		return true
	})
	return configs
}

func claudeThinkingDisabledByBody(body []byte) bool {
	switch strings.ToLower(strings.TrimSpace(ojson.GetBytesNoCopy(body, "thinking.type").String())) {
	case "disabled", "between_tools":
		return true
	}
	return false
}

func extractClaudeDirectiveConfigs(body []byte) []ThinkingConfig {
	if len(body) == 0 || !ojson.ValidBytes(body) {
		return nil
	}
	messages := ojson.GetBytesNoCopy(body, "messages")
	if !messages.IsArray() {
		return nil
	}
	var configs []ThinkingConfig
	messages.ForEach(func(_, message ojson.Result) bool {
		if !strings.EqualFold(strings.TrimSpace(message.Get("role").String()), "system") {
			return true
		}
		effort := message.Get("output_config.effort")
		if effort.Type == ojson.String {
			if config := thinkingConfigFromLevelString(effort.String()); hasThinkingConfig(config) {
				configs = append(configs, config)
			}
		}
		return true
	})
	return configs
}
