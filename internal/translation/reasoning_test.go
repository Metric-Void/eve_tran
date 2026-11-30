package translation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
)

func TestReasoningProviderMappings(t *testing.T) {
	for _, test := range []struct {
		driver  string
		enabled bool
		effort  string
		budget  int
	}{
		{"openai", true, "low", 0}, {"openai", false, "", 0},
		{"openrouter", true, "low", 0}, {"openrouter", true, "", 1024}, {"openrouter", false, "", 0},
		{"anthropic", true, "", 1024}, {"anthropic", false, "", 0},
	} {
		t.Run(test.driver+test.effort+map[bool]string{true: " enabled", false: " disabled"}[test.enabled], func(t *testing.T) {
			t.Setenv("REASONING_FIXTURE_KEY", "not-a-real-provider-key")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch test.driver {
				case "openai":
					want := test.effort
					if !test.enabled {
						want = "none"
					}
					if body["reasoning_effort"] != want || body["reasoning"] != nil {
						t.Error("wrong OpenAI reasoning fields")
					}
				case "openrouter":
					reasoning, ok := body["reasoning"].(map[string]any)
					if !ok || reasoning["enabled"] != test.enabled {
						t.Error("wrong OpenRouter reasoning control")
					}
					if test.effort != "" && reasoning["effort"] != test.effort {
						t.Error("missing reasoning effort")
					}
					if test.budget > 0 && reasoning["max_tokens"] != float64(test.budget) {
						t.Error("missing reasoning token budget")
					}
				case "anthropic":
					thinking, ok := body["thinking"].(map[string]any)
					if !ok {
						t.Error("Anthropic thinking missing")
						break
					}
					want := "disabled"
					if test.enabled {
						want = "enabled"
					}
					if thinking["type"] != want || (test.enabled && thinking["budget_tokens"] != float64(test.budget)) {
						t.Error("wrong Anthropic thinking fields")
					}
					if choice, ok := body["tool_choice"].(map[string]any); ok && test.enabled &&
						(choice["type"] == "tool" || choice["type"] == "any") {
						t.Error("thinking must not force a named tool")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if test.driver == "anthropic" {
					input := map[string]any{}
					_ = json.Unmarshal([]byte(validResult), &input)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "fixture", "type": "message", "role": "assistant", "model": "fixture",
						"content":     []any{map[string]any{"type": "tool_use", "id": "final", "name": "submit_translation", "input": input}},
						"stop_reason": "tool_use", "usage": map[string]int{"input_tokens": 10, "output_tokens": 10}})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "fixture", "object": "chat.completion", "model": "fixture",
						"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": validResult}}},
						"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "cost": 0.00001}})
				}
			}))
			defer server.Close()
			cfg := config.Defaults().LLM
			cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, test.driver, "fixture", server.URL, "REASONING_FIXTURE_KEY"
			cfg.SystemPrompt = "Translate using the supplied terminology."
			cfg.MaxToolRounds = 0
			if test.driver == "anthropic" {
				cfg.OutputStrategy = "terminal_tool"
			}
			cfg.Reasoning = config.Reasoning{Enabled: &test.enabled, Effort: test.effort, BudgetTokens: test.budget}
			provider, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, trace := debugtrace.New(context.Background())
			if _, err := provider.Translate(ctx, Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
				t.Fatal(err)
			}
			events, _ := trace.Snapshot()
			raw, _ := json.Marshal(events)
			if strings.Contains(string(raw), "not-a-real-provider-key") || !strings.Contains(string(raw), "provider.http") {
				t.Fatal("provider diagnostics missing or credentials leaked")
			}
		})
	}
}
