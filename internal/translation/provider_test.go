package translation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type fakeModel struct {
	responses []*schema.Message
	inputs    [][]*schema.Message
	options   []*model.Options
}

func (f *fakeModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	f.inputs = append(f.inputs, append([]*schema.Message{}, input...))
	f.options = append(f.options, model.GetCommonOptions(nil, opts...))
	if len(f.responses) == 0 {
		return nil, errors.New("unexpected model invocation")
	}
	out := f.responses[0]
	f.responses = f.responses[1:]
	return out, nil
}

func (*fakeModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("not used")
}

func (f *fakeModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return f, nil
}

const validResult = `{"text":"乌鸦级","action":"translated","detected_languages":["en"]}`

func TestEinoAutomaticRetrievalAndTool(t *testing.T) {
	cm := &fakeModel{responses: []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "lookup1", Type: "function", Function: schema.FunctionCall{
				Name: "search_terms", Arguments: `{"query":"Raven"}`,
			},
		}}},
		{Role: schema.Assistant, Content: validResult},
	}}
	e := &Eino{model: cm, settings: config.Defaults().LLM}
	result, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, []glossary.Term{
		{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}},
	})
	if err != nil || result.Text != "乌鸦级" {
		t.Fatalf("translation: %#v %v", result, err)
	}
	if !strings.Contains(cm.inputs[0][1].Content, "ship") {
		t.Fatal("automatic retrieval not supplied before first generation")
	}
	if !strings.Contains(cm.inputs[0][0].Content, "Chinese (zh)") ||
		!strings.Contains(cm.inputs[0][1].Content, `"source_text":"Raven"`) {
		t.Fatal("trusted target instruction/source-text distinction missing")
	}
	if len(cm.inputs) != 2 || cm.inputs[1][3].Role != schema.Tool ||
		cm.inputs[1][3].ToolCallID != "lookup1" || !strings.Contains(cm.inputs[1][3].Content, "乌鸦级") {
		t.Fatal("tool result not delivered to model")
	}
}

func TestScopedRetrieverUsedForBothAutomaticAndToolPaths(t *testing.T) {
	searches := 0
	source := retrieval.SearchFunc(func(_ context.Context, _ string, _ int) ([]glossary.Term, error) {
		searches++
		return []glossary.Term{{
			ID: "authorized", Slang: glossary.Aliases{"开cyno"}, Names: map[string]string{"en": "cyno"},
			Context: "Use only in informal activation commands",
		}}, nil
	})
	cm := &fakeModel{responses: []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "lookup", Type: "function",
			Function: schema.FunctionCall{Name: "search_terms", Arguments: `{"query":"开cyno"}`},
		}}},
		{Role: schema.Assistant, Content: validResult},
	}}
	e := &Eino{model: cm, settings: config.Defaults().LLM}
	_, err := e.Translate(context.Background(), Request{Text: "开cyno", TargetLanguage: "en", Retriever: source}, nil)
	if err != nil || searches != 2 {
		t.Fatalf("shared scoped retrieval path: searches=%d error=%v", searches, err)
	}
	if !strings.Contains(cm.inputs[0][1].Content, "开cyno") ||
		!strings.Contains(cm.inputs[1][3].Content, "informal activation") {
		t.Fatal("slang/context was omitted from automatic or tool grounding")
	}
}

func TestProtectedContentFailureUsesBoundedOutputRepair(t *testing.T) {
	for _, strategy := range []string{"native_json_schema", "terminal_tool"} {
		t.Run(strategy, func(t *testing.T) {
			messages := []*schema.Message{}
			for _, raw := range []string{
				`{"text":"转移13艘舰船。","action":"translated","detected_languages":["en"]}`,
				`{"text":"转移12艘舰船。","action":"translated","detected_languages":["en"]}`,
			} {
				message := &schema.Message{Role: schema.Assistant, Content: raw}
				if strategy == "terminal_tool" {
					message.Content = ""
					message.ToolCalls = []schema.ToolCall{{ID: "final", Type: "function", Function: schema.FunctionCall{Name: "submit_translation", Arguments: raw}}}
				}
				messages = append(messages, message)
			}
			cm := &fakeModel{responses: messages}
			cfg := config.Defaults().LLM
			cfg.OutputStrategy, cfg.OutputRepairAttempts, cfg.MaxToolRounds = strategy, 1, 0
			provider := &Eino{model: cm, settings: cfg}
			result, err := provider.Translate(context.Background(), Request{Text: "Move 12 ships.", TargetLanguage: "zh"}, nil)
			if err != nil || result.Text != "转移12艘舰船。" || len(cm.inputs) != 2 {
				t.Fatalf("protected repair: %#v %v", result, err)
			}
		})
	}
}

func TestEinoTerminalTool(t *testing.T) {
	cm := &fakeModel{responses: []*schema.Message{{
		Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "final", Type: "function", Function: schema.FunctionCall{
				Name: "submit_translation", Arguments: validResult,
			},
		}},
	}}}
	cfg := config.Defaults().LLM
	cfg.OutputStrategy, cfg.MaxToolRounds = "terminal_tool", 0
	e := &Eino{model: cm, settings: cfg}
	if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
		t.Fatal(err)
	}
	if cm.options[0].ToolChoice == nil || *cm.options[0].ToolChoice != schema.ToolChoiceForced {
		t.Fatal("terminal output was not forced at the budget boundary")
	}
}

func finalTool(id, arguments string) schema.ToolCall {
	return schema.ToolCall{
		ID: id, Type: "function",
		Function: schema.FunctionCall{Name: "submit_translation", Arguments: arguments},
	}
}

func TestStructuredOutputRepairsAreBounded(t *testing.T) {
	bad := `{"text":"x","action":"invalid","detected_languages":["en"]}`
	for _, strategy := range []string{"native_json_schema", "terminal_tool"} {
		for _, attempts := range []int{0, 1} {
			t.Run(strategy+string(rune('0'+attempts)), func(t *testing.T) {
				first := &schema.Message{Role: schema.Assistant, Content: bad}
				second := &schema.Message{Role: schema.Assistant, Content: validResult}
				if strategy == "terminal_tool" {
					first.ToolCalls = []schema.ToolCall{finalTool("invalid", bad)}
					second.ToolCalls = []schema.ToolCall{finalTool("corrected", validResult)}
				}
				cm := &fakeModel{responses: []*schema.Message{first, second}}
				cfg := config.Defaults().LLM
				cfg.OutputStrategy, cfg.OutputRepairAttempts, cfg.MaxToolRounds = strategy, attempts, 0
				e := &Eino{model: cm, settings: cfg}
				result, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil)
				if attempts == 0 {
					if err == nil || len(cm.inputs) != 1 {
						t.Fatal("disabled repair unexpectedly retried")
					}
				} else if err != nil || result.Text != "乌鸦级" || len(cm.inputs) != 2 {
					t.Fatalf("bounded correction failed: %#v %v", result, err)
				}
			})
		}
	}
}

func TestMultipleFinalSubmissionsCanBeRepaired(t *testing.T) {
	cm := &fakeModel{responses: []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{
			finalTool("one", validResult), finalTool("two", validResult),
		}},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{finalTool("final", validResult)}},
	}}
	cfg := config.Defaults().LLM
	cfg.OutputStrategy, cfg.OutputRepairAttempts, cfg.MaxToolRounds = "terminal_tool", 1, 0
	e := &Eino{model: cm, settings: cfg}
	if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(cm.inputs) != 2 || len(cm.inputs[1]) != 5 ||
		cm.inputs[1][3].ToolCallID != "one" || cm.inputs[1][4].ToolCallID != "two" {
		t.Fatal("every rejected final call must receive matching correction feedback")
	}
	if cm.options[1].ToolChoice == nil || *cm.options[1].ToolChoice != schema.ToolChoiceForced {
		t.Fatal("repair must force final submission, not allow further lookups")
	}
}

func TestRepairExhaustion(t *testing.T) {
	bad := &schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{finalTool("bad", `{}`)}}
	cm := &fakeModel{responses: []*schema.Message{bad, bad}}
	cfg := config.Defaults().LLM
	cfg.OutputStrategy, cfg.OutputRepairAttempts, cfg.MaxToolRounds = "terminal_tool", 1, 0
	e := &Eino{model: cm, settings: cfg}
	if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err == nil ||
		len(cm.inputs) != 2 {
		t.Fatal("repair exhaustion did not stop within the configured bound")
	}
}

func TestTerminalToolDoesNotRequireNativeResponseFormat(t *testing.T) {
	t.Setenv("EVE_TRAN_TEST_KEY", "not-a-real-provider-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["response_format"] != nil || body["output_config"] != nil {
			t.Error("terminal-tool workaround must not require native structured-output parameters")
		}
		choice, ok := body["tool_choice"].(map[string]any)
		if !ok || choice["function"].(map[string]any)["name"] != "submit_translation" {
			t.Error("final submission was not forced through tool calling")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat_test", "object": "chat.completion", "model": "test",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{map[string]any{
						"id": "final", "type": "function",
						"function": map[string]any{"name": "submit_translation", "arguments": validResult},
					}},
				},
			}},
		})
	}))
	defer server.Close()
	cfg := config.Defaults().LLM
	cfg.Enabled, cfg.Driver, cfg.Model, cfg.APIKeyEnv = true, "openrouter", "test", "EVE_TRAN_TEST_KEY"
	cfg.SystemPrompt = "Translate using the supplied terminology."
	cfg.BaseURL, cfg.OutputStrategy, cfg.MaxToolRounds = server.URL, "terminal_tool", 0
	provider, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEinoRejectsToolBudgetAndTruncation(t *testing.T) {
	for _, response := range []*schema.Message{
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "lookup", Function: schema.FunctionCall{Name: "search_terms", Arguments: `{"query":"Raven"}`},
		}}},
		{Role: schema.Assistant, Content: validResult, ResponseMeta: &schema.ResponseMeta{FinishReason: "length"}},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "unsafe", Function: schema.FunctionCall{Name: "execute_sql", Arguments: `{}`},
		}}},
	} {
		cfg := config.Defaults().LLM
		cfg.MaxToolRounds = 0
		e := &Eino{model: &fakeModel{responses: []*schema.Message{response}}, settings: cfg}
		if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err == nil {
			t.Fatal("accepted unsafe or incomplete response")
		}
	}
}

func TestNonTextSkipsModel(t *testing.T) {
	e := &Eino{settings: config.Defaults().LLM}
	result, err := e.Translate(context.Background(), Request{Text: " 123 🚀\n", TargetLanguage: "fr"}, nil)
	if err != nil || result.Action != UnchangedNonText || result.Text != " 123 🚀\n" {
		t.Fatalf("nontext result: %#v %v", result, err)
	}
}

func TestProviderHTTPAdapters(t *testing.T) {
	for _, driver := range []string{"openai", "openrouter", "anthropic"} {
		t.Run(driver, func(t *testing.T) {
			t.Setenv("EVE_TRAN_TEST_KEY", "secret-not-for-logs")
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if r.Header.Get("X-Organization-Route") != "test" {
					t.Error("configured header was not forwarded")
				}
				if len(body["tools"].([]any)) == 0 {
					t.Error("tools missing")
				}
				w.Header().Set("Content-Type", "application/json")
				if driver == "anthropic" {
					if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "secret-not-for-logs" ||
						body["output_config"] != nil {
						t.Errorf("invalid Anthropic request: %s", r.URL.Path)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "msg_test", "type": "message", "role": "assistant", "model": "test",
						"content":     []any{map[string]any{"type": "text", "text": validResult}},
						"stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
					})
					return
				}
				if r.URL.Path != "/v1/chat/completions" ||
					r.Header.Get("Authorization") != "Bearer secret-not-for-logs" || body["response_format"] != nil {
					t.Errorf("invalid OpenAI-style request: %s", r.URL.Path)
				}
				if driver == "openrouter" {
					if body["provider"].(map[string]any)["require_parameters"] != true {
						t.Error("OpenRouter must require supported parameters")
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "chat_test", "object": "chat.completion", "model": "test",
					"choices": []any{map[string]any{
						"index": 0, "finish_reason": "stop",
						"message": map[string]any{"role": "assistant", "content": validResult},
					}},
					"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
				})
			}))
			defer server.Close()
			cfg := config.Defaults().LLM
			cfg.Enabled, cfg.Driver, cfg.Model, cfg.APIKeyEnv = true, driver, "test", "EVE_TRAN_TEST_KEY"
			cfg.SystemPrompt = "Translate using the supplied terminology."
			cfg.BaseURL = server.URL + "/v1"
			if driver == "anthropic" {
				cfg.BaseURL = server.URL
			}
			cfg.Headers = map[string]string{"X-Organization-Route": "test"}
			cfg.Timeout = 5 * time.Second
			provider, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			result, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil)
			if err != nil || result.Text != "乌鸦级" || requests != 1 {
				t.Fatalf("adapter result: %#v %v (%d requests)", result, err, requests)
			}
		})
	}
}
