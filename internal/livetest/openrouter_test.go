// Package livetest contains explicitly opt-in, tightly budgeted provider checks.
package livetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"eve-tran/api"
	"eve-tran/internal/config"
	"eve-tran/internal/httpapi"
	appruntime "eve-tran/internal/runtime"
	"eve-tran/internal/translation"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

type budgetTransport struct {
	mu        sync.Mutex
	requests  int
	statuses  []int
	remaining int
	summaries []responseSummary
}

type responseSummary struct {
	FinishReasons []string
	ToolNames     []string
	OutputTokens  int
}

func (b *budgetTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	if b.requests >= 2 || b.remaining == 0 {
		b.mu.Unlock()
		return nil, errors.New("live-test HTTP request budget exhausted")
	}
	b.requests++
	b.remaining--
	b.mu.Unlock()
	response, err := http.DefaultTransport.RoundTrip(r)
	if response != nil {
		b.mu.Lock()
		b.statuses = append(b.statuses, response.StatusCode)
		b.mu.Unlock()
		if response.StatusCode == 200 {
			data, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
			_ = response.Body.Close()
			if readErr != nil || len(data) > 1<<20 {
				return nil, errors.New("live response exceeded bounded diagnostic buffer")
			}
			response.Body = io.NopCloser(bytes.NewReader(data))
			var metadata struct {
				Choices []struct {
					Finish  string `json:"finish_reason"`
					Message struct {
						Tools []struct {
							Function struct {
								Name string `json:"name"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"message"`
				} `json:"choices"`
				Usage struct {
					Tokens int `json:"completion_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(data, &metadata) == nil {
				summary := responseSummary{OutputTokens: metadata.Usage.Tokens}
				for _, choice := range metadata.Choices {
					summary.FinishReasons = append(summary.FinishReasons, choice.Finish)
					for _, call := range choice.Message.Tools {
						// Only report known tool names, never arbitrary model-generated text.
						if call.Function.Name == "submit_translation" || call.Function.Name == "search_terms" {
							summary.ToolNames = append(summary.ToolNames, call.Function.Name)
						}
					}
				}
				b.mu.Lock()
				b.summaries = append(b.summaries, summary)
				b.mu.Unlock()
			}
		}
	}
	return response, err
}

func TestConfiguredOpenRouter(t *testing.T) {
	path := os.Getenv("EVE_TRAN_LIVE_CONFIG")
	if path == "" {
		t.Skip("opt in through the Docker Compose live profile")
	}
	if err := config.LoadDotEnv(path); err != nil {
		t.Fatal("could not load optional live-test .env")
	}
	if os.Getenv("EVE_TRAN_TEST_DATABASE_URL") == "" {
		t.Fatal("live smoke requires the Compose test database")
	}
	// Do not print YAML, tokens, provider bodies, or original user configuration.
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("could not open live configuration")
	}
	defer file.Close()
	cfg := config.Defaults()
	decoder := yaml.NewDecoder(io.LimitReader(file, 1<<20))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal("live configuration is not valid YAML")
	}
	if !cfg.LLM.Enabled || cfg.LLM.Driver != "openrouter" {
		t.Fatal("this credit-bounded smoke requires the configured OpenRouter driver")
	}
	if strings.HasPrefix(cfg.LLM.APIKeyEnv, "sk-") {
		// Compatibility for the supplied local config only. The real config is
		// untouched and the token is never copied to a file or command line.
		t.Setenv("EVE_TRAN_LIVE_API_KEY", cfg.LLM.APIKeyEnv)
		cfg.LLM.APIKeyEnv = "EVE_TRAN_LIVE_API_KEY"
		t.Log("using misplaced api_key_env token in memory; normal app config expects an environment-variable name")
	}
	if strategy := os.Getenv("EVE_TRAN_LIVE_OUTPUT_STRATEGY"); strategy != "" {
		cfg.LLM.OutputStrategy = strategy
		t.Log("using an explicit live-test output-strategy override; no automatic fallback is enabled")
	}
	maxCases := 2
	if value := os.Getenv("EVE_TRAN_LIVE_MAX_CASES"); value != "" {
		maxCases, err = strconv.Atoi(value)
		if err != nil || maxCases < 1 || maxCases > 2 {
			t.Fatal("live max cases must be 1 or 2")
		}
	}
	// This smoke tests final translation, not reasoning quality. Do not let hidden
	// reasoning consume the small output budget before the terminal tool is emitted.
	if cfg.LLM.ExtraBody == nil {
		cfg.LLM.ExtraBody = map[string]any{}
	}
	cfg.LLM.ExtraBody["reasoning"] = map[string]any{"enabled": false}
	for scope, name := range cfg.Glossaries {
		if !filepath.IsAbs(name) {
			cfg.Glossaries[scope] = filepath.Join(filepath.Dir(path), name)
		}
	}
	for _, name := range []*string{&cfg.LLM.APIKeyFile, &cfg.Rerank.APIKeyFile} {
		if *name != "" && !filepath.IsAbs(*name) {
			*name = filepath.Join(filepath.Dir(path), *name)
		}
	}
	cfg.LLM.MaxOutputTokens = min(cfg.LLM.MaxOutputTokens, 512)
	cfg.LLM.MaxToolRounds, cfg.LLM.MaxToolCalls = 0, 0
	cfg.LLM.OutputRepairAttempts = 0
	cfg.Rerank.Enabled = false // Never spend on a second provider during chat smoke.
	cfg.Database.Enabled, cfg.Database.URLEnv = true, "EVE_TRAN_TEST_DATABASE_URL"
	clientKey := uuid.NewString()
	hash := sha256.Sum256([]byte(clientKey))
	cfg.APIKeys = []config.APIKey{{ID: "live-smoke", Scope: "shared", SHA256: hex.EncodeToString(hash[:])}}
	if err := cfg.Validate(); err != nil {
		t.Fatal("live configuration is invalid after applying safety budgets")
	}
	checkCapabilities(t, cfg.LLM)
	sanitized, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal("could not prepare live configuration")
	}
	copyPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(copyPath, sanitized, 0600); err != nil {
		t.Fatal("could not prepare bounded live configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	budget := &budgetTransport{}
	store, err := appruntime.New(ctx, copyPath, func(ctx context.Context, settings config.LLM) (translation.Translator, error) {
		return translation.NewWithTransport(ctx, settings, budget)
	})
	if err != nil {
		t.Fatal("could not prepare runtime and Compose database for live testing")
	}
	defer store.Close()
	router, err := httpapi.New(store, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal("could not construct live API")
	}
	tests := []struct {
		text, target, action string
	}{
		{"Move the Raven to Jita.", "zh", translation.Translated},
		{"  我们已经准备好了。\n", "zh", translation.UnchangedTarget},
	}
	for _, test := range tests[:maxCases] {
		budget.mu.Lock()
		budget.remaining = 1 // A failed SDK attempt cannot retry over the network.
		budget.mu.Unlock()
		payload, _ := json.Marshal(api.TranslationRequest{Text: test.text, TargetLanguage: test.target})
		request := httptest.NewRequest("POST", "/v1/translate", bytes.NewReader(payload)).WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+clientKey)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Fatalf("live API returned HTTP %d; provider statuses=%v metadata=%+v; stopping without fallback or further checks",
				response.Code, budget.statuses, budget.summaries)
		}
		var result api.TranslationResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || string(result.Action) != test.action {
			t.Fatal("live result failed action/schema checks; stopping without additional requests")
		}
		if test.action == translation.UnchangedTarget && result.Text != test.text {
			t.Fatal("live passthrough did not preserve the exact original input")
		}
		if test.action == translation.Translated && (result.Text == test.text ||
			!strings.Contains(result.Text, "乌鸦") || !strings.Contains(result.Text, "吉他")) {
			t.Fatal("live translation did not use the expected Chinese glossary terms")
		}
		t.Logf("passed %s", test.action)
	}
	t.Logf("live provider requests=%d (hard limit 2, maximum 512 output tokens each)", budget.requests)
}

func checkCapabilities(t *testing.T, cfg config.LLM) {
	t.Helper()
	base := cfg.BaseURL
	if base == "" {
		base = "https://openrouter.ai/api/v1"
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() != "openrouter.ai" {
		t.Log("custom OpenRouter-compatible endpoint: public metadata preflight is unavailable")
		return
	}
	// Public model metadata is not a generation request and carries no credentials.
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(strings.TrimRight(base, "/") + "/models/" + cfg.Model + "/endpoints")
	if err != nil {
		t.Fatal("OpenRouter metadata preflight failed; no generation requests attempted")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("configured model metadata is unavailable; no generation requests attempted")
	}
	var metadata struct {
		Data struct {
			Endpoints []struct {
				Parameters []string `json:"supported_parameters"`
			} `json:"endpoints"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&metadata); err != nil {
		t.Fatal("invalid model metadata; no generation requests attempted")
	}
	for _, endpoint := range metadata.Data.Endpoints {
		params := map[string]bool{}
		for _, param := range endpoint.Parameters {
			params[param] = true
		}
		if params["tools"] && params["tool_choice"] &&
			(cfg.OutputStrategy == "terminal_tool" || params["structured_outputs"] || params["response_format"]) {
			return
		}
	}
	t.Fatal("configured model does not advertise the selected tools/output combination; no generation requests attempted (an explicit terminal_tool override may be tested separately)")
}
