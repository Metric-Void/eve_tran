package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/translation"
)

func TestProviderHTTPFailureLogsStatusBodyAndRequestIDs(t *testing.T) {
	const providerKey = "fixture-provider-key-never-log"
	t.Setenv("FAILURE_LOG_PROVIDER_KEY", providerKey)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "upstream-request-401")
		w.WriteHeader(401)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"message": "Model routing rejected; echoed key " + providerKey + " and client " + token,
			"type":    "authentication_error",
		}})
	}))
	defer upstream.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Model, cfg.APIKeyEnv, cfg.BaseURL = true, "fixture", "FAILURE_LOG_PROVIDER_KEY", upstream.URL
	cfg.SystemPrompt = "Operator instructions not logged by default."
	provider, err := translation.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler, logs := setup(t, provider)
	response := send(handler, "POST", "/v1/translate", `{"text":"Private source Raven","target_language":"zh"}`, token, "application/json")
	if response.Code != 502 {
		t.Fatalf("expected failed upstream request: %d %s", response.Code, response.Body)
	}
	for _, want := range []string{"translation failed", `"stage":"generation"`, `"driver":"openai"`, `"model":"fixture"`,
		`"llm_http_status":401`, "upstream-request-401", "Model routing rejected", response.Header().Get("X-Request-ID")} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing failure diagnostic %q: %s", want, logs)
		}
	}
	for _, secret := range []string{providerKey, token, "Private source", cfg.SystemPrompt} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("credential or disabled prompt field leaked: %q", secret)
		}
	}
	if strings.Contains(response.Body.String(), "Model routing rejected") || strings.Contains(response.Body.String(), "upstream-request-401") {
		t.Fatal("trusted diagnostics were returned to the API client")
	}
}

func TestValidationFailureLogsModelOutputAndOptInPrompt(t *testing.T) {
	t.Setenv("FAILURE_LOG_PROVIDER_KEY", "test-provider-key")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "fixture", "object": "chat.completion", "model": "fixture",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Unstructured provider answer"}}},
		})
	}))
	defer upstream.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Model, cfg.APIKeyEnv, cfg.BaseURL = true, "fixture", "FAILURE_LOG_PROVIDER_KEY", upstream.URL
	cfg.SystemPrompt = "Visible operator prompt for failure investigation."
	provider, err := translation.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler, logs, _ := setupConfigured(t, provider, func(c *config.Config) { c.Logging.Prompts = true })
	response := send(handler, "POST", "/v1/translate", `{"text":"Private source Raven","target_language":"zh"}`, token, "application/json")
	if response.Code != 502 {
		t.Fatalf("expected output validation failure: %d %s", response.Code, response.Body)
	}
	for _, want := range []string{`"stage":"validation"`, "structured result is not a JSON object",
		"Unstructured provider answer", cfg.SystemPrompt, "Private source Raven", `"finish_reason":"stop"`,
		`"generation_attempt":2`, `"finalization_attempts":1`, `"output_phase":"native_finalization"`, `"repair_attempts":0`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing validation diagnostic %q: %s", want, logs)
		}
	}
	if strings.Contains(response.Body.String(), "Unstructured provider answer") {
		t.Fatal("provider output leaked to the public error response")
	}
}

func TestSuccessfulTranslationDoesNotLogPromptOrOutput(t *testing.T) {
	t.Setenv("FAILURE_LOG_PROVIDER_KEY", "test-provider-key")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "fixture", "object": "chat.completion", "model": "fixture",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": `{"text":"乌鸦级","action":"translated","detected_languages":["en"]}`}}},
		})
	}))
	defer upstream.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Model, cfg.APIKeyEnv, cfg.BaseURL = true, "fixture", "FAILURE_LOG_PROVIDER_KEY", upstream.URL
	cfg.SystemPrompt = "Secret operator prompt not logged on success."
	provider, err := translation.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler, logs, _ := setupConfigured(t, provider, func(c *config.Config) { c.Logging.Prompts = true })
	response := send(handler, "POST", "/v1/translate", `{"text":"Private source Raven","target_language":"zh"}`, token, "application/json")
	if response.Code != 200 {
		t.Fatalf("unexpected failure: %d %s", response.Code, response.Body)
	}
	for _, private := range []string{cfg.SystemPrompt, "Private source Raven", "乌鸦级", "model_output", "translation failed"} {
		if strings.Contains(logs.String(), private) {
			t.Fatalf("success logged private diagnostic content: %q", private)
		}
	}
}
