package translation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/failurelog"
)

func TestServerToolWireMergeAndTranslationBudget(t *testing.T) {
	t.Setenv("SERVER_TOOL_TEST_KEY", "fixture")
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		turn := requests % 3
		requests++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		tools, _ := body["tools"].([]any)
		if turn > 0 {
			raw, _ := json.Marshal(body["messages"])
			if !bytes.Contains(raw, []byte("external EVE test reference")) {
				t.Error("server reference excerpts lost across client tool rounds/finalization")
			}
		}
		if turn < 2 {
			if len(tools) != 2 || body["max_tool_calls"] != float64(2-turn) || body["response_format"] != nil {
				t.Errorf("bad exploration payload: %v", body)
			} else {
				if tools[0].(map[string]any)["type"] != "function" || tools[1].(map[string]any)["type"] != "openrouter:web_search" {
					t.Error("server tool replaced the local glossary function")
				}
				parameters := tools[1].(map[string]any)["parameters"].(map[string]any)
				if parameters["engine"] != "exa" {
					t.Error("unbounded native search was selected")
				}
			}
			fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","annotations":[{"type":"url_citation","url_citation":{"url":"https://www.eveonline.com/","title":"Reference","content":"external EVE test reference"}}],"tool_calls":[{"id":"lookup-%d","type":"function","function":{"name":"search_terms","arguments":"{\"query\":\"Raven\"}"}}]}}],"usage":{"server_tool_use_details":{"tool_calls_requested":1,"tool_calls_executed":1,"web_search_requests":1}}}`, turn)
		} else {
			if len(tools) != 0 || body["max_tool_calls"] != nil || body["response_format"] == nil {
				t.Errorf("finalization was not tool-free: %v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": validResult},
			}}})
		}
	}))
	defer server.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, "openrouter", "fixture", server.URL, "SERVER_TOOL_TEST_KEY"
	cfg.OutputStrategy = "native_json_schema"
	cfg.SystemPrompt = "Translate the complete source using supplied terminology."
	cfg.MaxToolRounds = 2
	cfg.ServerTools = config.ServerTools{Enabled: true, MaxCallsPerTranslation: 2, Tools: []config.ServerTool{{Type: "openrouter:web_search"}}}
	provider, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// A shared provider must reset server budgets for every translation.
	for at := 0; at < 2; at++ {
		result, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil)
		if err != nil || result.Text == "" {
			t.Fatalf("round trip: %+v %v", result, err)
		}
	}
	if requests != 6 {
		t.Fatalf("unexpected generations: %d", requests)
	}
}

func TestServerToolsWithoutLocalLookupsAndDuringRepairs(t *testing.T) {
	for _, strategy := range []string{"native_json_schema", "prompt_json", "terminal_tool"} {
		t.Run(strategy, func(t *testing.T) {
			t.Setenv("SERVER_TOOL_TEST_KEY", "fixture")
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				tools, _ := body["tools"].([]any)
				hasServer := false
				for _, tool := range tools {
					if tool.(map[string]any)["type"] == "openrouter:datetime" {
						hasServer = true
					}
				}
				if hasServer != (requests == 1) {
					t.Errorf("server tools enabled on wrong turn: %d %v", requests, body)
				}
				if requests == 1 && body["response_format"] != nil {
					t.Error("server-only exploration was skipped")
				}
				content := "A prose draft."
				if requests == 2 {
					content = validResult
				}
				message := map[string]any{"role": "assistant", "content": content}
				if strategy == "terminal_tool" && requests == 2 {
					message["tool_calls"] = []any{map[string]any{"id": "final", "type": "function", "function": map[string]any{"name": "submit_translation", "arguments": validResult}}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": message}},
					"usage": map[string]any{"server_tool_use_details": map[string]int{"tool_calls_requested": 1, "tool_calls_executed": 1}}})
			}))
			defer server.Close()
			cfg := config.Defaults().LLM
			cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, "openrouter", "fixture", server.URL, "SERVER_TOOL_TEST_KEY"
			cfg.OutputStrategy, cfg.MaxToolRounds, cfg.MaxToolCalls, cfg.OutputRepairAttempts = strategy, 0, 0, 1
			cfg.SystemPrompt = "Translate the complete source using supplied terminology."
			cfg.ServerTools = config.ServerTools{Enabled: true, MaxCallsPerTranslation: 2, Tools: []config.ServerTool{{Type: "openrouter:datetime"}}}
			provider, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
				t.Fatal(err)
			}
			if requests != 2 {
				t.Fatalf("unexpected generations: %d", requests)
			}
		})
	}
}

func TestServerToolTransportGuardsAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name, payload, response string
		enabled, wantErr        bool
		used                    int
	}{
		{"disabled_unchanged", `{"tools":[]}`, `{}`, false, false, 0},
		{"no_activity", `{}`, `{"usage":{}}`, true, false, 0},
		{"usage", `{}`, `{"usage":{"server_tool_use_details":{"tool_calls_requested":1,"tool_calls_executed":1}}}`, true, false, 1},
		{"rejected_attempt", `{}`, `{"usage":{"server_tool_use_details":{"tool_calls_requested":1,"tool_calls_executed":0}}}`, true, false, 1},
		{"over_budget", `{}`, `{"usage":{"server_tool_use_details":{"tool_calls_requested":3,"tool_calls_executed":3}}}`, true, false, 3},
		{"negative", `{}`, `{"usage":{"server_tool_use_details":{"tool_calls_executed":-1}}}`, true, true, 0},
		{"malformed_response", `{}`, `not JSON`, true, true, 0},
		{"schema_conflict", `{"response_format":{}}`, `{}`, true, true, 0},
		{"stop_override", `{"stop_server_tools_when":[]}`, `{}`, true, true, 0},
		{"null_request", `null`, `{}`, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &serverToolRun{settings: config.ServerTools{Enabled: true, MaxCallsPerTranslation: 2, Tools: []config.ServerTool{{Type: "openrouter:datetime"}}}}
			ctx := context.WithValue(context.Background(), serverToolContextKey{}, serverToolTurn{run: run, enabled: tc.enabled})
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://openrouter.ai/api/v1/chat/completions", strings.NewReader(tc.payload))
			transport := serverToolTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				if !tc.enabled && !bytes.Equal(raw, []byte(tc.payload)) {
					t.Error("disabled transport changed request")
				}
				if tc.enabled && r.ContentLength != int64(len(raw)) {
					t.Error("stale content length")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			})}
			response, err := transport.RoundTrip(req)
			if response != nil {
				_ = response.Body.Close()
			}
			if (err != nil) != tc.wantErr || run.used != tc.used {
				t.Fatalf("err=%v used=%d", err, run.used)
			}
		})
	}
}

func TestConcurrentServerToolBudgetsAreIsolated(t *testing.T) {
	t.Setenv("SERVER_TOOL_TEST_KEY", "fixture")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["max_tool_calls"] != float64(1) || body["response_format"] != nil {
			t.Errorf("shared or exhausted server allowance: %v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": validResult}}},
			"usage":   map[string]any{"server_tool_use_details": map[string]int{"tool_calls_requested": 1, "tool_calls_executed": 1}},
		})
	}))
	defer server.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, "openrouter", "fixture", server.URL, "SERVER_TOOL_TEST_KEY"
	cfg.SystemPrompt, cfg.OutputStrategy, cfg.MaxToolRounds = "Translate the source.", "native_json_schema", 0
	cfg.ServerTools = config.ServerTools{Enabled: true, MaxCallsPerTranslation: 1, Tools: []config.ServerTool{{Type: "openrouter:datetime"}}}
	provider, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for at := 0; at < 12; at++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestServerToolBudgetClampsEachRequestAndStopsAtExhaustion(t *testing.T) {
	run := &serverToolRun{settings: config.ServerTools{Enabled: true, MaxCallsPerTranslation: 31,
		Tools: []config.ServerTool{{Type: "openrouter:datetime"}}}}
	requests := 0
	transport := serverToolTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		want := 30
		if requests == 2 {
			want = 1
		}
		if requests == 3 {
			if body["tools"] != nil || body["max_tool_calls"] != nil {
				t.Error("exhausted allowance was reused")
			}
			want = 0
		} else if body["max_tool_calls"] != float64(want) {
			t.Errorf("per-request limit: %v want %d", body, want)
		}
		data := fmt.Sprintf(`{"usage":{"server_tool_use_details":{"tool_calls_requested":%d,"tool_calls_executed":%d}}}`, want, want)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}, nil
	})}
	for at := 0; at < 3; at++ {
		ctx := context.WithValue(context.Background(), serverToolContextKey{}, serverToolTurn{run: run, enabled: true})
		request, _ := http.NewRequestWithContext(ctx, "POST", "https://openrouter.ai/api/v1/chat/completions", strings.NewReader(`{}`))
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	if run.used != 31 || run.remaining() != 0 {
		t.Fatalf("unexpected final budget: %+v", run)
	}
}

func TestWebFetchWireDeclaration(t *testing.T) {
	for _, engine := range []string{"", "openrouter", "exa", "parallel", "firecrawl"} {
		t.Run("engine_"+engine, func(t *testing.T) {
			parameters := map[string]any{"max_content_tokens": 1234, "max_uses": 2,
				"allowed_domains": []string{"eveonline.com"}, "blocked_domains": []string{"bad.eveonline.com"}}
			if engine != "" {
				parameters["engine"] = engine
			}
			settings := config.ServerTools{Enabled: true, MaxCallsPerTranslation: 2,
				Tools: []config.ServerTool{{Type: "openrouter:web_fetch", Parameters: parameters}}}
			if err := settings.Validate("openrouter"); err != nil {
				t.Fatal(err)
			}
			run := &serverToolRun{settings: settings}
			transport := serverToolTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				tools, _ := body["tools"].([]any)
				if len(tools) != 1 {
					t.Fatal("fetch declaration missing")
				}
				tool := tools[0].(map[string]any)
				params := tool["parameters"].(map[string]any)
				wantEngine := engine
				if wantEngine == "" {
					wantEngine = "openrouter"
				}
				if tool["type"] != "openrouter:web_fetch" || params["engine"] != wantEngine || params["max_content_tokens"] != float64(1234) ||
					params["allowed_domains"] == nil || params["blocked_domains"] == nil || body["max_tool_calls"] != float64(2) {
					t.Errorf("fetch serialization changed configuration: %v", body)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"usage":{}}`))}, nil
			})}
			ctx := context.WithValue(context.Background(), serverToolContextKey{}, serverToolTurn{run: run, enabled: true})
			request, _ := http.NewRequestWithContext(ctx, "POST", "https://openrouter.ai/api/v1/chat/completions", strings.NewReader(`{}`))
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if engine == "" && parameters["engine"] != nil {
				t.Error("default fetch engine mutated shared configuration")
			}
		})
	}
}

func TestParallelServerOverrunStillFinalizesTerminalOutput(t *testing.T) {
	t.Setenv("SERVER_TOOL_TEST_KEY", "fixture")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tools, _ := body["tools"].([]any)
		message := map[string]any{"role": "assistant"}
		finish := "tool_calls"
		switch requests {
		case 1, 2:
			if body["max_tool_calls"] != float64(2) || body["parallel_tool_calls"] != false {
				t.Errorf("bad server allowance/serialization: %v", body)
			}
			if len(tools) != 4 {
				t.Errorf("lost a local/server tool: %v", tools)
			}
			for _, raw := range tools {
				tool := raw.(map[string]any)
				if strings.HasPrefix(tool["type"].(string), "openrouter:") {
					if tool["parameters"].(map[string]any)["max_uses"] != float64(2) {
						t.Error("per-tool max_uses missing")
					}
				}
			}
			if requests == 1 {
				message["tool_calls"] = []any{
					map[string]any{"id": "lookup-a", "type": "function", "function": map[string]any{"name": "search_terms", "arguments": `{"query":"Raven"}`}},
					map[string]any{"id": "lookup-b", "type": "function", "function": map[string]any{"name": "search_terms", "arguments": `{"query":"Raven"}`}},
				}
			} else {
				message["content"] = "乌鸦\naction: translated\ndetected_languages: [en]"
				finish = "stop"
			}
		case 3:
			if len(tools) != 1 || body["max_tool_calls"] != nil || body["response_format"] != nil {
				t.Errorf("terminal finalization was not isolated: %v", body)
			}
			message["tool_calls"] = []any{map[string]any{"id": "final", "type": "function", "function": map[string]any{"name": "submit_translation", "arguments": validResult}}}
		default:
			t.Error("unexpected extra generation")
		}
		response := map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}}}
		if requests == 2 {
			response["usage"] = map[string]any{"server_tool_use_details": map[string]int{"tool_calls_requested": 3, "tool_calls_executed": 3, "web_search_requests": 2}}
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, "openrouter", "fixture", server.URL, "SERVER_TOOL_TEST_KEY"
	cfg.SystemPrompt, cfg.OutputStrategy, cfg.OutputRepairAttempts = "Translate the source.", "terminal_tool", 0
	cfg.MaxToolRounds, cfg.MaxToolCalls = 5, 100
	cfg.ServerTools = config.ServerTools{Enabled: true, MaxCallsPerTranslation: 2, Tools: []config.ServerTool{
		{Type: "openrouter:web_search"}, {Type: "openrouter:web_fetch"},
	}}
	provider, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := failurelog.New(context.Background(), failurelog.Defaults())
	result, err := provider.Translate(ctx, Request{Text: "Raven", TargetLanguage: "zh"}, nil)
	if err != nil || result.Text == "" || requests != 3 {
		t.Fatalf("valid upstream response became a 502: result=%+v requests=%d err=%v", result, requests, err)
	}
	attrs := failurelog.Fields(ctx, errors.New("inspect counters"))
	fields := map[string]any{}
	for at := 0; at < len(attrs); at += 2 {
		fields[attrs[at].(string)] = attrs[at+1]
	}
	if fields["server_tool_calls"] != 3 || fields["server_tool_budget_overrun"] != true || fields["finalization_attempts"] != 1 || fields["repair_attempts"] != 0 {
		t.Fatalf("overrun/finalization counters incorrect: %v", fields)
	}
}
