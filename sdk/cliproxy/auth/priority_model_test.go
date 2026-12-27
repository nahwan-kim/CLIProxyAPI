package auth

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestApplyAuthPriorityMetadataModelPriority(t *testing.T) {
	auth := &Auth{ID: "model-priority"}
	ApplyAuthPriorityMetadata(auth, map[string]any{
		"priority":       float64(10),
		"model_priority": map[string]any{" Claude-Opus-* ": float64(0), "claude-sonnet-5-5": "3"},
	})
	if got, want := auth.Attributes[AttributeModelPriority], "claude-opus-*=0,claude-sonnet-5-5=3"; got != want {
		t.Fatalf("model_priority attribute = %q, want %q", got, want)
	}

	invalids := []any{
		"claude-*=1",
		map[string]any{"claude-*": 1.5},
		map[string]any{"a,b": float64(1)},
		map[string]any{" ": float64(1)},
		map[string]any{"Claude-*": float64(1), "claude-*": float64(2)},
	}
	for _, invalid := range invalids {
		ApplyAuthPriorityMetadata(auth, map[string]any{"model_priority": invalid})
		if got, want := auth.Attributes[AttributeModelPriority], "claude-opus-*=0,claude-sonnet-5-5=3"; got != want {
			t.Errorf("invalid model_priority %v replaced the attribute: %q, want %q", invalid, got, want)
		}
	}

	ApplyAuthPriorityMetadata(auth, map[string]any{"priority": float64(1)})
	if got, want := auth.Attributes[AttributeModelPriority], "claude-opus-*=0,claude-sonnet-5-5=3"; got != want {
		t.Errorf("missing model_priority key replaced the attribute: %q, want %q", got, want)
	}
	if errApply := ApplyAuthModelPriorityMetadata(auth, map[string]any{"model_priority": map[string]any{"claude-*": json.Number("-2")}}); errApply != nil {
		t.Fatalf("json.Number priority rejected: %v", errApply)
	}
	if got, want := auth.Attributes[AttributeModelPriority], "claude-*=-2"; got != want {
		t.Errorf("json.Number model_priority attribute = %q, want %q", got, want)
	}
	ApplyAuthPriorityMetadata(auth, map[string]any{"model_priority": map[string]any{}})
	if got, ok := auth.Attributes[AttributeModelPriority]; ok {
		t.Fatalf("empty model_priority kept attribute %q", got)
	}
}

func TestAuthPriorityForModel(t *testing.T) {
	auth := &Auth{Attributes: map[string]string{
		"priority":             "10",
		AttributeModelPriority: "claude-*=7,claude-opus-*=0,claude-opus-5-5=3",
	}}
	for model, want := range map[string]int{
		"Claude-Opus-5-5(high)": 3,  // exact pattern after suffix and case normalization
		"claude-opus-6":         0,  // longest wildcard
		"claude-fable-5-2":      7,  // shorter wildcard
		"gpt-6.2-astra":         10, // no rule
		"":                      10,
	} {
		if got := authPriorityForModel(auth, model); got != want {
			t.Errorf("authPriorityForModel(%q) = %d, want %d", model, got, want)
		}
	}
	if got := authPriorityForModel(auth.Clone(), "claude-opus-6"); got != 0 {
		t.Errorf("clone priority = %d, want the rule to carry over", got)
	}

	projected := []*Auth{auth.Clone()}
	projectRoutePriority(projected, "claude-opus-6")
	if got := authPriorityForModel(projected[0], "gpt-6.2-astra"); got != 0 {
		t.Errorf("projected priority = %d, want the request model's 0 for any lookup", got)
	}
	if got := authPriorityForModel(projected[0].Clone(), "gpt-6.2-astra"); got != 10 {
		t.Errorf("clone of a projected auth = %d, want the projection dropped", got)
	}
}

// Direct selector callers pass auths without a request projection; an explicit session must
// still choose by the requested model's priority.
func TestSessionAffinitySelectorHonorsModelPriorityWithSession(t *testing.T) {
	selector := NewSessionAffinitySelector(&RoundRobinSelector{})
	t.Cleanup(selector.Stop)
	preferred := &Auth{ID: "sa-preferred", Provider: "codex", Status: StatusActive, Attributes: map[string]string{
		"priority": "10", AttributeModelPriority: "sa-shared-*=0",
	}}
	fallback := &Auth{ID: "sa-fallback", Provider: "codex", Status: StatusActive}
	pick := func(model string, session int) string {
		t.Helper()
		opts := cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{fmt.Sprintf("sa-%s-%d", model, session)}}}
		auth, errPick := selector.Pick(context.Background(), "codex", model, opts, []*Auth{preferred, fallback})
		if errPick != nil {
			t.Fatalf("Pick(%s): %v", model, errPick)
		}
		return auth.ID
	}
	seen := map[string]int{}
	for session := range 4 {
		if got := pick("sa-preferred-model", session); got != preferred.ID {
			t.Fatalf("preferred model session %d picked %s", session, got)
		}
		seen[pick("sa-shared-model", session)]++
	}
	if seen[preferred.ID] == 0 || seen[fallback.ID] == 0 {
		t.Fatalf("shared model picks = %v, want both credentials", seen)
	}
}

// One credential is preferred for every model but one; the other is its fallback. The shared
// model must spread across both credentials and the preferred model must fail over on quota,
// on the legacy pick (SelectAuth), the scheduler fast path and the session-affinity selector.
func TestManagerModelPriorityRoutesPerModel(t *testing.T) {
	withQuotaCooldownEnabled(t)
	const preferredModel, sharedModel = "mp-preferred-model", "mp-shared-model"
	for name, newSelector := range map[string]func() Selector{
		"round-robin":          func() Selector { return &RoundRobinSelector{} },
		"weighted-round-robin": func() Selector { return &WeightedRoundRobinSelector{} },
		"session-affinity":     func() Selector { return NewSessionAffinitySelector(&RoundRobinSelector{}) },
	} {
		for _, path := range []string{"select", "execute"} {
			t.Run(name+"/"+path, func(t *testing.T) {
				ctx := context.Background()
				selector := newSelector()
				if affinity, ok := selector.(*SessionAffinitySelector); ok {
					t.Cleanup(affinity.Stop)
				}
				manager := NewManager(nil, selector, nil)
				manager.SetRetryConfig(0, 0, 0)
				preferredID, fallbackID := "mp-preferred-"+t.Name(), "mp-fallback-"+t.Name()
				preferred := &Auth{ID: preferredID, Provider: "codex", Status: StatusActive, Attributes: map[string]string{}}
				ApplyAuthPriorityMetadata(preferred, map[string]any{
					"priority":       float64(10),
					"model_priority": map[string]any{"mp-shared-*": float64(0)},
				})
				fallback := &Auth{ID: fallbackID, Provider: "codex", Status: StatusActive}
				for _, candidate := range []*Auth{preferred, fallback} {
					registry.GetGlobalRegistry().RegisterClient(candidate.ID, "codex", []*registry.ModelInfo{{ID: preferredModel}, {ID: sharedModel}})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(candidate.ID) })
					if _, errRegister := manager.Register(ctx, candidate); errRegister != nil {
						t.Fatal(errRegister)
					}
				}
				manager.RegisterExecutor(&mockCustomErrorExecutor{
					identifier: "codex",
					executeFn: func(_ context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
						return cliproxyexecutor.Response{Payload: []byte(auth.ID)}, nil
					},
				})

				session := 0
				pick := func(model string) string {
					t.Helper()
					session++
					opts := cliproxyexecutor.Options{
						Metadata: map[string]any{},
						Headers:  http.Header{"X-Session-Id": []string{fmt.Sprintf("mp-session-%d", session)}},
					}
					if path == "select" {
						auth, errSelect := manager.SelectAuth(ctx, "codex", model, opts)
						if errSelect != nil {
							t.Fatalf("SelectAuth(%s): %v", model, errSelect)
						}
						return auth.ID
					}
					response, errExecute := manager.Execute(ctx, []string{"codex"}, cliproxyexecutor.Request{Model: model}, opts)
					if errExecute != nil {
						t.Fatalf("Execute(%s): %v", model, errExecute)
					}
					return string(response.Payload)
				}

				for i := range 3 {
					if got := pick(preferredModel); got != preferredID {
						t.Fatalf("preferred model pick %d = %s, want %s", i, got, preferredID)
					}
				}
				seen := map[string]int{}
				for range 4 {
					seen[pick(sharedModel)]++
				}
				if seen[preferredID] == 0 || seen[fallbackID] == 0 {
					t.Fatalf("shared model picks = %v, want both credentials", seen)
				}

				retryAfter := time.Hour
				manager.MarkResult(ctx, Result{
					AuthID: preferredID, Provider: "codex", Model: preferredModel, RetryAfter: &retryAfter,
					Error: &Error{HTTPStatus: http.StatusTooManyRequests, Message: "model quota"},
				})
				if got := pick(preferredModel); got != fallbackID {
					t.Fatalf("preferred model pick after quota = %s, want fallback %s", got, fallbackID)
				}
			})
		}
	}
}

// Plugins see and are narrowed to the requested model's priorities, not the base ones, both in
// a full scheduler pick and in a session-binding recommendation.
func TestPluginSelectionUsesModelPriority(t *testing.T) {
	preferred := &Auth{ID: "ps-preferred", Provider: "codex", Status: StatusActive, Attributes: map[string]string{
		"priority": "10", AttributeModelPriority: "ps-shared-*=-1",
	}}
	fallback := &Auth{ID: "ps-fallback", Provider: "codex", Status: StatusActive}
	candidates := []*Auth{preferred, fallback}

	for model, want := range map[string]*Auth{"ps-other": preferred, "ps-shared-model": fallback} {
		plugin := &fakePluginScheduler{handled: true, resp: pluginapi.SchedulerPickResponse{Handled: true, AuthID: want.ID}}
		decision, errPick := NewPluginSchedulerPlan(plugin).Pick(t.Context(), PluginSchedulerRequest{Provider: "codex", Model: model, Candidates: candidates})
		if errPick != nil || decision.Auth != want {
			t.Fatalf("Pick(%s) = %+v, %v, want %s", model, decision.Auth, errPick, want.ID)
		}
		if got := plugin.requests[0].Candidates; len(got) != 1 || got[0].ID != want.ID || got[0].Priority != authPriorityForModel(want, model) {
			t.Fatalf("Pick(%s) offered %+v, want only %s", model, got, want.ID)
		}
	}

	var offered map[string]int
	advisor := &testBindingAdvisorScheduler{advisorActive: true, advise: func(_ context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
		offered = map[string]int{}
		for _, candidate := range req.Candidates {
			offered[candidate.ID] = candidate.Priority
		}
		return pluginapi.SchedulerPickResponse{Handled: true, AuthID: fallback.ID}, true, nil
	}}
	advice, errAdvise := AdviseSessionBinding(t.Context(), advisor, SessionBindingRequest{Candidates: candidates, Model: "ps-shared-model"})
	if errAdvise != nil || advice.Auth != fallback {
		t.Fatalf("AdviseSessionBinding = %+v, %v", advice.Auth, errAdvise)
	}
	if offered[preferred.ID] != -1 || offered[fallback.ID] != 0 {
		t.Fatalf("advisor saw priorities %v, want preferred -1 and fallback 0", offered)
	}
}
