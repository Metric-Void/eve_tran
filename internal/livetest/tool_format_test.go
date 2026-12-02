package livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"
	"eve-tran/internal/translation"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

// Explicitly opt-in: at most two HTTP generation requests to the selected model
// and route. No private glossary, database writes, repairs, or alternative models.
func TestTerminalToolRouteLiveProbe(t *testing.T) {
	toolRouteLiveProbe(t, "terminal_tool")
}

func TestNativeTwoPhaseRouteLiveProbe(t *testing.T) {
	toolRouteLiveProbe(t, "native_json_schema")
}

func TestOpenRouterServerToolsLiveProbe(t *testing.T) {
	if os.Getenv("EVE_TRAN_SERVER_TOOLS_LIVE") != "1" {
		t.Skip("set EVE_TRAN_SERVER_TOOLS_LIVE=1 as well as an explicit tool-format config")
	}
	toolRouteLiveProbe(t, "server_tools")
}

func TestOpenRouterWebSearchLiveProbe(t *testing.T) {
	if os.Getenv("EVE_TRAN_SERVER_TOOLS_WEB_LIVE") != "1" {
		t.Skip("set EVE_TRAN_SERVER_TOOLS_WEB_LIVE=1 plus an explicit tool-format config; can incur search charges")
	}
	toolRouteLiveProbe(t, "server_web_search")
}

func toolRouteLiveProbe(t *testing.T, strategy string) {
	t.Helper()
	path := os.Getenv("EVE_TRAN_TOOL_FORMAT_LIVE_CONFIG")
	modelName := os.Getenv("EVE_TRAN_TOOL_FORMAT_MODEL")
	if path == "" {
		t.Skip("set tool-format live config explicitly; model defaults to that configuration")
	}
	if envPath := os.Getenv("EVE_TRAN_TOOL_FORMAT_ENV_FILE"); envPath != "" {
		if err := godotenv.Load(envPath); err != nil {
			t.Fatal("could not load selected provider environment")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("could not read live configuration")
	}
	cfg := config.Defaults()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal("could not decode live configuration")
	}
	llm := cfg.LLM
	if modelName == "" {
		modelName = llm.Model
	}
	route := "automatic OpenRouter routing"
	if llm.Driver != "openrouter" || strings.TrimRight(llm.BaseURL, "/") != "https://openrouter.ai/api/v1" {
		t.Fatal("probe requires the official OpenRouter endpoint")
	}
	if llm.APIKeyFile != "" && !filepath.IsAbs(llm.APIKeyFile) {
		llm.APIKeyFile = filepath.Join(filepath.Dir(path), llm.APIKeyFile)
	}
	llm.Enabled, llm.Model, llm.OutputStrategy = true, modelName, strategy
	serverMode := strategy == "server_tools" || strategy == "server_web_search"
	if serverMode {
		llm.OutputStrategy = "native_json_schema"
	}
	llm.ServerTools = config.ServerTools{}
	llm.SystemPrompt = "Translate the Chinese source to English. Before final submission you MUST call search_terms with query probe-orchid. The exact English translation is only in that tool's result; do not guess. Then call submit_translation with text set to that exact English name, action translated, and detected_languages [zh]."
	if llm.OutputStrategy == "native_json_schema" {
		llm.SystemPrompt = "Translate the Chinese source to English. Before answering you MUST call search_terms exactly once with query probe-orchid. Do not issue any additional lookup for the source text or any other query: this synthetic test allows only one lookup call. The exact English translation is only in that tool's result; do not guess. After the result return JSON with text set to that exact English name, action translated, and detected_languages [zh]."
	}
	if serverMode {
		llm.ServerTools = config.ServerTools{Enabled: true, MaxCallsPerTranslation: 1,
			Tools: []config.ServerTool{{Type: "openrouter:datetime", Parameters: map[string]any{"timezone": "UTC"}}}}
		llm.SystemPrompt += " Also call the available OpenRouter datetime tool exactly once to check the current UTC time before finalizing. Do not include the date/time in the translation. The dictionary lookup and datetime check are both required for this synthetic protocol test."
		if strategy == "server_web_search" {
			llm.ServerTools.Tools = []config.ServerTool{{Type: "openrouter:web_search", Parameters: map[string]any{
				"engine": "exa", "max_results": 1, "max_characters": 1000, "max_uses": 1,
				"allowed_domains": []string{"eveonline.com"},
			}}}
			llm.SystemPrompt = "Translate the Chinese source to English. Before answering you MUST call search_terms exactly once with query probe-orchid. Do not issue other local dictionary lookups. The exact English name is only available from that result. Also perform exactly one web search for the public query 'EVE Online official website site:eveonline.com' using the server web search tool. Never include the source message or glossary terms in the web query. This is a synthetic protocol test requiring both tools. After the results return JSON with text using that exact English name, action translated, and detected_languages [zh]. Do not include web research commentary or citations in the translation."
		}
	}
	llm.MaxOutputTokens, llm.MaxToolRounds, llm.MaxToolCalls, llm.OutputRepairAttempts = 2048, 1, 1, 0
	llm.Timeout = 60 * time.Second
	// Generic OpenRouter routing: never pin a provider in these live controls.
	llm.ExtraBody = cloneMatrixExtras(llm.ExtraBody)
	budget := &toolFormatBudget{nativeAllowed: llm.OutputStrategy == "native_json_schema"}
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	provider, err := translation.NewWithTransport(ctx, llm, budget)
	if err != nil {
		t.Fatal("could not prepare selected live provider")
	}
	lookups := 0
	source := retrieval.SearchFunc(func(_ context.Context, query string, _ int) ([]glossary.Term, error) {
		if query != "probe-orchid" {
			return []glossary.Term{}, nil // Upfront retrieval must not reveal the answer.
		}
		lookups++
		return []glossary.Term{{ID: "synthetic", Names: map[string]string{"zh": "风铃", "en": "Silver Orchard"}}}, nil
	})
	result, err := provider.Translate(ctx, translation.Request{
		Text: "请翻译暗号风铃，用工具获取英文。", TargetLanguage: "en", Retriever: source,
	}, nil)
	secret, _ := config.Secret(llm.APIKeyEnv, llm.APIKeyFile, true)
	report := map[string]any{"model": modelName, "provider": route, "strategy": strategy, "requests": budget.records,
		"lookup_calls": lookups, "result": result}
	if err != nil {
		report["error"] = err.Error()
	}
	if reportPath := os.Getenv("EVE_TRAN_TOOL_FORMAT_REPORT"); reportPath != "" {
		data, _ := json.MarshalIndent(report, "", "  ")
		if secret != "" {
			data = bytes.ReplaceAll(data, []byte(secret), []byte("[REDACTED]"))
		}
		if writeErr := os.WriteFile(reportPath, data, 0600); writeErr != nil {
			t.Fatal("could not save selected private probe report")
		}
	}
	if err != nil {
		message := err.Error()
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
		t.Fatalf("bounded %s probe failed: requests=%d lookups=%d error=%s", strategy, budget.calls, lookups, message)
	}
	// The application requires translation of the complete original source, not
	// just the name embedded in its sentence. Accept surrounding translated prose.
	if !strings.Contains(result.Text, "Silver Orchard") || lookups != 1 || budget.calls != 2 {
		t.Fatalf("unexpected tool round trip: text=%q lookups=%d requests=%d", result.Text, lookups, budget.calls)
	}
	if budget.native != budget.nativeAllowed {
		t.Fatal("native schema usage did not match the selected finalization strategy")
	}
	if serverMode {
		executed := float64(0)
		searches := float64(0)
		for _, record := range budget.records {
			response, _ := record["response"].(map[string]any)
			usage, _ := response["usage"].(map[string]any)
			details, _ := usage["server_tool_use_details"].(map[string]any)
			if n, ok := details["tool_calls_executed"].(float64); ok {
				executed += n
			}
			if n, ok := details["web_search_requests"].(float64); ok {
				searches += n
			}
		}
		if executed != 1 {
			t.Fatalf("expected one server-executed tool call, got %v", executed)
		}
		if strategy == "server_web_search" && searches < 1 {
			t.Fatal("provider did not report an executed web search")
		}
	}
	t.Logf("model=%s provider=%s strategy=%s requests=%d lookup_calls=%d final=%q native_schema_sent=%t",
		modelName, route, strategy, budget.calls, lookups, result.Text, budget.native)
}

type toolFormatBudget struct {
	mu            sync.Mutex
	calls         int
	native        bool
	nativeAllowed bool
	records       []map[string]any
}

func (b *toolFormatBudget) RoundTrip(request *http.Request) (*http.Response, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls >= 2 || !strings.HasSuffix(request.URL.Path, "/chat/completions") {
		return nil, errors.New("live probe HTTP budget exhausted")
	}
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, errors.New("could not inspect synthetic probe request")
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(data, &body) != nil {
		return nil, errors.New("invalid synthetic probe request")
	}
	if _, exists := body["response_format"]; exists {
		b.native = true
		var tools []json.RawMessage
		_ = json.Unmarshal(body["tools"], &tools)
		if !b.nativeAllowed || len(tools) != 0 || body["tool_choice"] != nil {
			return nil, errors.New("probe combined native schema with tools or sent an unexpected schema")
		}
	}
	request.Body = io.NopCloser(bytes.NewReader(data))
	b.calls++
	response, err := http.DefaultTransport.RoundTrip(request)
	record := map[string]any{"request": json.RawMessage(data)}
	b.records = append(b.records, record)
	if err != nil {
		record["transport_error"] = err.Error()
		return response, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	_ = response.Body.Close()
	if readErr != nil || len(raw) > 1<<20 {
		return nil, errors.New("could not read bounded synthetic probe response")
	}
	record["status"] = response.StatusCode
	var decoded any
	if json.Unmarshal(raw, &decoded) == nil {
		record["response"] = decoded
	} else {
		record["response"] = string(raw)
	}
	response.Body = io.NopCloser(bytes.NewReader(raw))
	return response, nil
}
