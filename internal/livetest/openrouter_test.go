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
	"eve-tran/internal/sdetest"
	"eve-tran/internal/translation"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

type budgetTransport struct {
	mu         sync.Mutex
	requests   int
	statuses   []int
	remaining  int
	summaries  []responseSummary
	showOutput bool
}

type responseSummary struct {
	FinishReasons  []string
	ToolNames      []string
	OutputTokens   int
	Content        string
	FinalArguments []string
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
						Content string `json:"content"`
						Tools   []struct {
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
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
					if b.showOutput {
						summary.Content = boundedPublicReply(choice.Message.Content)
					}
					summary.FinishReasons = append(summary.FinishReasons, choice.Finish)
					for _, call := range choice.Message.Tools {
						// Only report known tool names, never arbitrary model-generated text.
						if call.Function.Name == "submit_translation" || call.Function.Name == "search_terms" {
							summary.ToolNames = append(summary.ToolNames, call.Function.Name)
						}
						if b.showOutput && call.Function.Name == "submit_translation" {
							summary.FinalArguments = append(summary.FinalArguments, boundedPublicReply(call.Function.Arguments))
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

func boundedPublicReply(value string) string {
	runes := []rune(value)
	return string(runes[:min(len(runes), 4096)])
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
		t.Log("using an explicit live-test output-strategy override")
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
	for _, field := range []string{"reasoning", "reasoning_effort", "thinking", "include_reasoning"} {
		delete(cfg.LLM.ExtraBody, field)
	}
	disabled := false
	cfg.LLM.Reasoning = config.Reasoning{Enabled: &disabled}
	cfg.Debug.Enabled = false // Never create a debug listener or debug-only key in a smoke.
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
	cfg.Retrieval.RerankAmbiguous = false
	cfg.Embedding.Enabled = false // Never start corpus indexing from a chat smoke.
	cfg.SDE.Enabled = false
	t.Setenv("EVE_TRAN_DATABASE_URL", "") // Prevent a host URL overriding the isolated test URL.
	// Keep all provider-visible data public and reproducible, including when
	// explicit diagnostics print the observed translation for these fixed cases.
	fixturePath := filepath.Join(t.TempDir(), "public-glossary.csv")
	const publicGlossary = "id,en,zh,slang,context\n" +
		"raven_ship,Raven,乌鸦级,乌鸦,Caldari battleship not the bird. Use shortened Chinese slang only in informal fleet chat.\n" +
		"jita,Jita,吉他,,Solar system not a musical instrument\n"
	if err := os.WriteFile(fixturePath, []byte(publicGlossary), 0600); err != nil {
		t.Fatal("could not prepare public live-test glossary")
	}
	cfg.Glossaries = map[string]string{"shared": fixturePath}
	cfg.Database.Enabled, cfg.Database.URLEnv = true, "EVE_TRAN_TEST_DATABASE_URL"
	t.Setenv("EVE_TRAN_TEST_DATABASE_URL", sdetest.DatabaseURL(t))
	clientKey := uuid.NewString()
	hash := sha256.Sum256([]byte(clientKey))
	cfg.APIKeys = []config.APIKey{{ID: "live-smoke", Scope: "shared", SHA256: hex.EncodeToString(hash[:])}}
	if err := cfg.Validate(); err != nil {
		t.Fatal("live configuration is invalid after applying safety budgets")
	}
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
	budget := &budgetTransport{showOutput: os.Getenv("EVE_TRAN_LIVE_SHOW_OUTPUT") == "1"}
	store, err := appruntime.New(ctx, copyPath, func(ctx context.Context, settings config.LLM) (translation.Translator, error) {
		provider, err := translation.NewWithTransport(ctx, settings, budget)
		if resolved, ok := provider.(interface{ OutputPlan() translation.OutputPlan }); ok {
			plan := resolved.OutputPlan()
			t.Logf("resolved output=%s tools=%t forced_final_tool=%t public_metadata=%t",
				plan.Strategy, plan.Tools, plan.ForcedToolChoice, plan.FromMetadata)
		}
		return provider, err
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
	if selected := os.Getenv("EVE_TRAN_LIVE_CASE"); selected != "" {
		found := false
		for _, test := range tests {
			if test.action == selected {
				tests = []struct{ text, target, action string }{test}
				found = true
				break
			}
		}
		if !found {
			t.Fatal("live case must be translated or unchanged_target_language")
		}
	}
	for _, test := range tests[:min(maxCases, len(tests))] {
		budget.mu.Lock()
		budget.remaining = 1 // A failed SDK attempt cannot retry over the network.
		budget.mu.Unlock()
		payload, _ := json.Marshal(api.TranslationRequest{Text: test.text, TargetLanguage: test.target})
		request := httptest.NewRequest("POST", "/v1/translate", bytes.NewReader(payload)).WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+clientKey)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if budget.showOutput {
			budget.mu.Lock()
			if len(budget.summaries) > 0 {
				last := budget.summaries[len(budget.summaries)-1]
				t.Logf("public fixture raw model reply: content=%q final_tool_arguments=%q finish=%v output_tokens=%d",
					last.Content, last.FinalArguments, last.FinishReasons, last.OutputTokens)
			}
			budget.mu.Unlock()
		}
		if response.Code != 200 {
			t.Fatalf("live API returned HTTP %d; provider statuses=%v metadata=%+v; stopping without fallback or further checks",
				response.Code, budget.statuses, budget.summaries)
		}
		var result api.TranslationResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || string(result.Action) != test.action {
			t.Fatal("live result failed action/schema checks; stopping without additional requests")
		}
		if os.Getenv("EVE_TRAN_LIVE_SHOW_OUTPUT") == "1" {
			t.Logf("public fixture: input=%q target=%s expected_action=%s observed_action=%s observed_text=%q",
				test.text, test.target, test.action, result.Action, result.Text)
			if test.action == translation.Translated {
				t.Logf("terminology assertions: contains_乌鸦=%t contains_吉他=%t text_changed=%t",
					strings.Contains(result.Text, "乌鸦"), strings.Contains(result.Text, "吉他"), result.Text != test.text)
			}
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
