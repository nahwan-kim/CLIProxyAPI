package auth

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	log "github.com/sirupsen/logrus"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
)

// AttributeFilePriority marks priority values inherited from a physical auth file.
const AttributeFilePriority = "file_priority"

// AttributeModelPriority holds per-model priority overrides as comma-joined "pattern=priority"
// pairs. Patterns use the excluded_models wildcard syntax and match the requested model name.
const AttributeModelPriority = "model_priority"

// ApplyAuthPriorityMetadata copies a valid file priority into an auth's metadata and routing attributes.
func ApplyAuthPriorityMetadata(auth *Auth, metadata map[string]any) {
	if auth == nil {
		return
	}
	if errModelPriority := ApplyAuthModelPriorityMetadata(auth, metadata); errModelPriority != nil {
		log.Warnf("auth %s: ignoring %v", auth.ID, errModelPriority)
	}
	delete(auth.Attributes, AttributeFilePriority)
	rawPriority, ok := metadata["priority"]
	if !ok {
		return
	}
	priority := ""
	switch value := rawPriority.(type) {
	case float64:
		priority = strconv.Itoa(int(value))
	case string:
		priority = strings.TrimSpace(value)
		if _, errAtoi := strconv.Atoi(priority); errAtoi != nil {
			return
		}
	default:
		return
	}
	if auth.Metadata == nil {
		auth.Metadata = make(map[string]any)
	}
	auth.Metadata["priority"] = rawPriority
	if auth.Attributes == nil {
		auth.Attributes = make(map[string]string)
	}
	auth.Attributes["priority"] = priority
	auth.Attributes[AttributeFilePriority] = "true"
}

// ApplyAuthModelPriorityMetadata copies a "model_priority" object (pattern -> priority) from
// metadata into the auth's metadata and routing attribute. A missing key leaves both untouched,
// like "priority"; null or an empty object clears them. Invalid rules change nothing.
func ApplyAuthModelPriorityMetadata(auth *Auth, metadata map[string]any) error {
	raw, ok := metadata[AttributeModelPriority]
	if !ok || auth == nil {
		return nil
	}
	rules, errRules := parseModelPriorityRules(raw)
	if errRules != nil {
		return fmt.Errorf("model_priority: %w", errRules)
	}
	if len(rules) == 0 {
		delete(auth.Metadata, AttributeModelPriority)
		delete(auth.Attributes, AttributeModelPriority)
		return nil
	}
	if auth.Metadata == nil {
		auth.Metadata = make(map[string]any)
	}
	auth.Metadata[AttributeModelPriority] = raw
	if auth.Attributes == nil {
		auth.Attributes = make(map[string]string)
	}
	pairs := make([]string, 0, len(rules))
	for _, rule := range rules {
		pairs = append(pairs, rule.pattern+"="+strconv.Itoa(rule.priority))
	}
	auth.Attributes[AttributeModelPriority] = strings.Join(pairs, ",")
	return nil
}

type modelPriorityRule struct {
	pattern  string
	priority int
}

// parseModelPriorityRules validates a model_priority object and returns its rules sorted by pattern.
func parseModelPriorityRules(raw any) ([]modelPriorityRule, error) {
	if raw == nil {
		return nil, nil
	}
	entries, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("want an object of model pattern to priority, got %T", raw)
	}
	rules := make([]modelPriorityRule, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for key, value := range entries {
		pattern := strings.ToLower(strings.TrimSpace(key))
		if pattern == "" || strings.ContainsAny(pattern, ",=") {
			return nil, fmt.Errorf("invalid model pattern %q", key)
		}
		if _, duplicate := seen[pattern]; duplicate {
			return nil, fmt.Errorf("duplicate model pattern %q", pattern)
		}
		seen[pattern] = struct{}{}
		priority, errPriority := modelPriorityValue(value)
		if errPriority != nil {
			return nil, fmt.Errorf("priority for %q: %w", key, errPriority)
		}
		rules = append(rules, modelPriorityRule{pattern: pattern, priority: priority})
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].pattern < rules[j].pattern })
	return rules, nil
}

// modelPriorityValue accepts the integer forms JSON decoders produce: float64, json.Number
// (decoders with UseNumber), Go integers, and numeric strings.
func modelPriorityValue(value any) (int, error) {
	switch typed := value.(type) {
	case float64:
		if typed != math.Trunc(typed) || typed > math.MaxInt32 || typed < math.MinInt32 {
			return 0, fmt.Errorf("want an integer, got %v", typed)
		}
		return int(typed), nil
	case int:
		return typed, nil
	case int64:
		return int(typed), nil
	case interface{ Int64() (int64, error) }:
		parsed, errInt := typed.Int64()
		if errInt != nil {
			return 0, fmt.Errorf("want an integer: %w", errInt)
		}
		return int(parsed), nil
	case string:
		parsed, errAtoi := strconv.Atoi(strings.TrimSpace(typed))
		if errAtoi != nil {
			return 0, fmt.Errorf("want an integer, got %q", typed)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("want an integer, got %T", value)
	}
}

// authPriorityForModel resolves an auth's priority for a requested model. A priority projected
// onto a request-scoped clone wins; otherwise the most specific matching model_priority rule
// applies (an exact pattern, then the longest wildcard pattern), else the auth-wide priority.
func authPriorityForModel(auth *Auth, model string) int {
	if auth == nil {
		return 0
	}
	if auth.hasRoutePriority {
		return auth.routePriority
	}
	if priority, ok := modelPriorityOverride(auth.Attributes[AttributeModelPriority], canonicalModelLookupKey(model)); ok {
		return priority
	}
	return authBasePriority(auth)
}

func modelPriorityOverride(rules, modelKey string) (int, bool) {
	if rules == "" || modelKey == "" {
		return 0, false
	}
	best, bestLen, matched := 0, -1, false
	for _, pair := range strings.Split(rules, ",") {
		pattern, rawPriority, ok := strings.Cut(pair, "=")
		if !ok || !modelconfig.MatchExcludedModelPattern(pattern, modelKey) {
			continue
		}
		priority, errAtoi := strconv.Atoi(rawPriority)
		if errAtoi != nil {
			continue
		}
		if !strings.Contains(pattern, "*") {
			// An exact name outranks every wildcard.
			return priority, true
		}
		if len(pattern) > bestLen {
			best, bestLen, matched = priority, len(pattern), true
		}
	}
	return best, matched
}

// projectRoutePriority pins each request-scoped clone to its priority for model, so priority
// consumers that see only the candidate list (tier narrowing, selectors, plugin schedulers)
// rank it as the route does. Clone drops the projection, so it never outlives the request.
func projectRoutePriority(clones []*Auth, model string) {
	for _, auth := range clones {
		if auth == nil {
			continue
		}
		auth.routePriority = authPriorityForModel(auth, model)
		auth.hasRoutePriority = true
	}
}
