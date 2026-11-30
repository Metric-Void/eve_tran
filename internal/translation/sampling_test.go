package translation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"eve-tran/internal/config"
)

func TestSamplingWireFields(t *testing.T) {
	for _, driver := range []string{"openai", "openrouter", "anthropic"} {
		for _, configured := range []bool{false, true} {
			t.Run(driver+map[bool]string{false: " defaults", true: " explicit"}[configured], func(t *testing.T) {
				t.Setenv("SAMPLING_FIXTURE_KEY", "fixture-key")
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					for name, want := range map[string]float64{"temperature": 0, "top_p": 0.8, "top_k": 40} {
						value, exists := body[name]
						if configured && (!exists || value != want) {
							t.Errorf("%s: got %v want %v", name, value, want)
						}
						if !configured && exists {
							t.Errorf("%s sent despite being omitted", name)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					if driver == "anthropic" {
						input := map[string]any{}
						_ = json.Unmarshal([]byte(validResult), &input)
						_ = json.NewEncoder(w).Encode(map[string]any{"id": "fixture", "type": "message", "role": "assistant", "model": "fixture",
							"content":     []any{map[string]any{"type": "tool_use", "id": "final", "name": "submit_translation", "input": input}},
							"stop_reason": "tool_use", "usage": map[string]int{"input_tokens": 10, "output_tokens": 10}})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"id": "fixture", "object": "chat.completion", "model": "fixture",
							"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": validResult}}}})
					}
				}))
				defer server.Close()
				cfg := config.Defaults().LLM
				cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, driver, "fixture", server.URL, "SAMPLING_FIXTURE_KEY"
				cfg.SystemPrompt = "Translate using the supplied terminology."
				cfg.MaxToolRounds = 0
				if driver == "anthropic" {
					cfg.OutputStrategy = "terminal_tool"
				}
				if configured {
					temperature, topP, topK := 0.0, 0.8, 40
					cfg.Temperature, cfg.TopP, cfg.TopK = &temperature, &topP, &topK
				}
				provider, err := New(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
					t.Fatal(err)
				}
				if calls != 1 {
					t.Fatalf("expected one request, got %d", calls)
				}
			})
		}
	}
}
