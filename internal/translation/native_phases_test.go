package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/failurelog"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"

	"github.com/cloudwego/eino/schema"
)

func TestNativeSchemaPhasesOnHTTPAdapters(t *testing.T) {
	const sourceText = "Move 12 Ravens to https://example.org/fleet"
	const resultJSON = `{"text":"把12艘乌鸦级转移至 https://example.org/fleet","action":"translated","detected_languages":["en"]}`
	type turn struct {
		answer string
		tool   bool
		native bool
	}
	cases := []struct {
		name          string
		rounds        int
		repairs       int
		turns         []turn
		finalizations int
		wantErr       bool
	}{
		{"direct_json", 3, 0, []turn{{answer: resultJSON}}, 0, false},
		{"direct_prose", 3, 0, []turn{{answer: "Here is my draft translation."}, {answer: resultJSON, native: true}}, 1, false},
		{"empty_json", 3, 0, []turn{{answer: `{"text":"","action":"translated","detected_languages":["en"]}`}, {answer: resultJSON, native: true}}, 1, false},
		{"invalid_protected_content", 3, 0, []turn{{answer: `{"text":"把乌鸦级转移走","action":"translated","detected_languages":["en"]}`}, {answer: resultJSON, native: true}}, 1, false},
		{"lookup_then_budget_final", 1, 0, []turn{{tool: true}, {answer: resultJSON, native: true}}, 1, false},
		{"lookup_then_direct_json", 3, 0, []turn{{tool: true}, {answer: resultJSON}}, 0, false},
		{"lookup_then_prose", 3, 0, []turn{{tool: true}, {answer: "Here is my draft translation."}, {answer: resultJSON, native: true}}, 1, false},
		{"lookups_disabled", 0, 0, []turn{{answer: resultJSON, native: true}}, 0, false},
		{"finalization_is_not_a_repair", 3, 0, []turn{{answer: "A draft."}, {answer: "Still not JSON.", native: true}}, 1, true},
		{"repair_after_finalization", 3, 1, []turn{{answer: "A draft."}, {answer: "Still not JSON.", native: true}, {answer: resultJSON, native: true}}, 1, false},
	}
	for _, driver := range []string{"openai", "openrouter", "anthropic"} {
		for _, tc := range cases {
			t.Run(driver+"/"+tc.name, func(t *testing.T) {
				t.Setenv("NATIVE_PHASE_FIXTURE_KEY", "test-key")
				requests, searches := 0, 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					at := requests
					requests++
					if at >= len(tc.turns) {
						t.Error("unexpected extra generation")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					next := tc.turns[at]
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					hasSchema := body["response_format"] != nil || body["output_config"] != nil
					tools, _ := body["tools"].([]any)
					if hasSchema != next.native {
						t.Errorf("turn %d: native schema=%t, want %t", at+1, hasSchema, next.native)
					}
					if next.native {
						if len(tools) != 0 || body["tool_choice"] != nil {
							t.Error("native finalization included callable tools")
						}
					} else if len(tools) != 1 {
						t.Error("tool selection should expose only the optional lookup")
					}
					raw, _ := json.Marshal(body)
					if !strings.Contains(string(raw), sourceText) ||
						!strings.Contains(string(raw), "authorized dictionary context") {
						t.Error("original source/terminology lost during phase transition")
					}
					if next.native && tc.finalizations > 0 && !strings.Contains(string(raw), "Tool exploration is complete") {
						t.Error("finalization did not explicitly close tool exploration")
					}
					w.Header().Set("Content-Type", "application/json")
					if driver == "anthropic" {
						content := []any{map[string]any{"type": "text", "text": next.answer}}
						finish := "end_turn"
						if next.tool {
							content = []any{map[string]any{"type": "tool_use", "id": fmt.Sprintf("lookup-%d", at),
								"name": "search_terms", "input": map[string]any{"query": "Raven"}}}
							finish = "tool_use"
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "fixture", "type": "message", "role": "assistant", "model": "fixture",
							"content": content, "stop_reason": finish,
							"usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
						})
					} else {
						message := map[string]any{"role": "assistant", "content": next.answer}
						finish := "stop"
						if next.tool {
							message["tool_calls"] = []any{map[string]any{"id": fmt.Sprintf("lookup-%d", at), "type": "function",
								"function": map[string]any{"name": "search_terms", "arguments": `{"query":"Raven"}`}}}
							finish = "tool_calls"
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "fixture", "object": "chat.completion", "model": "fixture",
							"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}},
						})
					}
				}))
				defer server.Close()
				cfg := config.Defaults().LLM
				cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, driver, "fixture", server.URL, "NATIVE_PHASE_FIXTURE_KEY"
				cfg.SystemPrompt, cfg.OutputStrategy = "Translate using contextual terminology.", "native_json_schema"
				cfg.MaxToolRounds, cfg.OutputRepairAttempts = tc.rounds, tc.repairs
				provider, err := New(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				ctx := failurelog.New(context.Background(), failurelog.Defaults())
				source := retrieval.SearchFunc(func(context.Context, string, int) ([]glossary.Term, error) {
					searches++
					return []glossary.Term{{ID: "authorized", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"},
						Context: "authorized dictionary context"}}, nil
				})
				result, err := provider.Translate(ctx, Request{Text: sourceText, TargetLanguage: "zh", Retriever: source}, nil)
				if (err != nil) != tc.wantErr || requests != len(tc.turns) {
					t.Fatalf("phase result: requests=%d result=%+v err=%v", requests, result, err)
				}
				wantSearches := 1
				for _, turn := range tc.turns {
					if turn.tool {
						wantSearches++
					}
				}
				if searches != wantSearches {
					t.Fatalf("lookup was forced, dropped or duplicated: %d want %d", searches, wantSearches)
				}
				attrs := failurelog.Fields(ctx, errors.New("inspect counters"))
				fields := map[string]any{}
				for at := 0; at < len(attrs); at += 2 {
					fields[attrs[at].(string)] = attrs[at+1]
				}
				if fields["finalization_attempts"] != tc.finalizations || fields["repair_attempts"] != tc.repairs {
					t.Fatalf("normal finalization consumed repair budget: %+v", fields)
				}
			})
		}
	}
}

func TestNativeFinalizationCannotExecuteToolsWithUnlimitedBudgets(t *testing.T) {
	agent := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, Content: "A draft."}}}
	final := &fakeModel{responses: []*schema.Message{lookupMessage(1)}}
	cfg := config.Defaults().LLM
	cfg.MaxToolRounds, cfg.MaxToolCalls = -1, -1
	e := &Eino{model: agent, nativeModel: final, settings: cfg}
	searches := 0
	source := retrieval.SearchFunc(func(context.Context, string, int) ([]glossary.Term, error) {
		searches++
		return []glossary.Term{}, nil
	})
	_, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh", Retriever: source}, nil)
	if err == nil || !strings.Contains(err.Error(), "during native finalization") || searches != 1 {
		t.Fatalf("schema-only phase executed or accepted a tool: searches=%d err=%v", searches, err)
	}
}

func TestNativePhaseDoesNotLeakToSubsequentRequests(t *testing.T) {
	agent := &fakeModel{responses: []*schema.Message{
		{Role: schema.Assistant, Content: "A draft."},
		{Role: schema.Assistant, Content: validResult},
	}}
	final := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, Content: validResult}}}
	e := &Eino{model: agent, nativeModel: final, settings: config.Defaults().LLM}
	for at := 0; at < 2; at++ {
		if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(agent.inputs) != 2 || len(final.inputs) != 1 || len(agent.inputs[1]) != 2 ||
		strings.Contains(agent.inputs[1][0].Content, "Tool exploration is complete") {
		t.Fatal("finalization state leaked into the next request")
	}
}
