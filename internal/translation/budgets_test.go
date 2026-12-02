package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

func lookupMessage(at int) *schema.Message {
	return &schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
		ID: fmt.Sprintf("lookup-%d", at), Type: "function",
		Function: schema.FunctionCall{Name: "search_terms", Arguments: `{"query":"Raven"}`},
	}}}
}

func TestUnlimitedLookupBudgetsExceedOldCaps(t *testing.T) {
	for _, limit := range []int{-1, 40} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			responses := []*schema.Message{}
			for at := 0; at < 40; at++ {
				responses = append(responses, lookupMessage(at))
			}
			responses = append(responses, &schema.Message{Role: schema.Assistant, Content: validResult})
			cm := &fakeModel{responses: responses}
			cfg := config.Defaults().LLM
			cfg.MaxToolRounds, cfg.MaxToolCalls = limit, limit
			e := &Eino{model: cm, settings: cfg}
			if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
				t.Fatal(err)
			}
			if len(cm.inputs) != 41 {
				t.Fatalf("lookup stopped early: %d requests", len(cm.inputs))
			}
		})
	}
}

func TestMixedFiniteUnlimitedAndZeroToolBudgets(t *testing.T) {
	for _, check := range []struct{ rounds, calls, allowed int }{
		{-1, 1, 1}, {1, -1, 1}, {0, -1, 0}, {-1, 0, 0},
	} {
		t.Run(fmt.Sprintf("%d/%d", check.rounds, check.calls), func(t *testing.T) {
			searches := 0
			source := retrieval.SearchFunc(func(context.Context, string, int) ([]glossary.Term, error) {
				searches++
				return []glossary.Term{}, nil
			})
			cm := &fakeModel{responses: []*schema.Message{lookupMessage(0), lookupMessage(1)}}
			cfg := config.Defaults().LLM
			cfg.MaxToolRounds, cfg.MaxToolCalls = check.rounds, check.calls
			e := &Eino{model: cm, settings: cfg}
			_, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh", Retriever: source}, nil)
			if err == nil || searches != 1+check.allowed {
				t.Fatalf("finite/zero side of mixed budget ignored: searches=%d error=%v", searches, err)
			}
		})
	}
}

func TestUnlimitedAndLargeRepairBudgets(t *testing.T) {
	for _, limit := range []int{-1, 4} {
		for _, strategy := range []string{"native_json_schema", "terminal_tool"} {
			t.Run(fmt.Sprintf("%s/%d", strategy, limit), func(t *testing.T) {
				responses := []*schema.Message{}
				for at := 0; at < 4; at++ {
					response := &schema.Message{Role: schema.Assistant, Content: `{}`}
					if strategy == "terminal_tool" {
						response.ToolCalls = []schema.ToolCall{finalTool(fmt.Sprint(at), `{}`)}
					}
					responses = append(responses, response)
				}
				final := &schema.Message{Role: schema.Assistant, Content: validResult}
				if strategy == "terminal_tool" {
					final.ToolCalls = []schema.ToolCall{finalTool("valid", validResult)}
				}
				cm := &fakeModel{responses: append(responses, final)}
				cfg := config.Defaults().LLM
				cfg.MaxToolRounds, cfg.OutputRepairAttempts, cfg.OutputStrategy = 0, limit, strategy
				e := &Eino{model: cm, settings: cfg}
				if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil || len(cm.inputs) != 5 {
					t.Fatalf("repair budget failed: requests=%d error=%v", len(cm.inputs), err)
				}
			})
		}
	}
}

func TestHugeBudgetsDoNotOverflowStepCount(t *testing.T) {
	cm := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, Content: validResult}}}
	cfg := config.Defaults().LLM
	cfg.MaxToolRounds, cfg.MaxToolCalls, cfg.OutputRepairAttempts = math.MaxInt, math.MaxInt, math.MaxInt
	e := &Eino{model: cm, settings: cfg}
	if _, err := e.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
		t.Fatal(err)
	}
}

type cancelRepairModel struct {
	*fakeModel
	cancel context.CancelFunc
}

func (m cancelRepairModel) Generate(ctx context.Context, messages []*schema.Message, options ...model.Option) (*schema.Message, error) {
	response, err := m.fakeModel.Generate(ctx, messages, options...)
	m.cancel()
	return response, err
}

func TestUnlimitedRepairStillHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, Content: `{}`}}}
	cfg := config.Defaults().LLM
	cfg.OutputStrategy, cfg.MaxToolRounds, cfg.OutputRepairAttempts = "prompt_json", 0, -1
	e := &Eino{model: cancelRepairModel{fake, cancel}, settings: cfg}
	_, err := e.Translate(ctx, Request{Text: "Raven", TargetLanguage: "zh"}, nil)
	if !errors.Is(err, context.Canceled) || len(fake.inputs) != 1 {
		t.Fatalf("unlimited repair ignored cancellation: %v", err)
	}
}

func TestOutputTokenLimitSerialization(t *testing.T) {
	t.Setenv("TOKEN_BUDGET_FIXTURE_KEY", "test-key")
	for _, driver := range []string{"openai", "openrouter", "anthropic"} {
		for _, limit := range []int{-1, 1, 100000} {
			t.Run(fmt.Sprintf("%s/%d", driver, limit), func(t *testing.T) {
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					tokenKey := "max_completion_tokens"
					if driver == "anthropic" {
						tokenKey = "max_tokens"
					}
					if limit == -1 {
						if _, exists := body["max_tokens"]; exists {
							t.Error("unlimited output serialized max_tokens")
						}
						if _, exists := body["max_completion_tokens"]; exists {
							t.Error("unlimited output serialized max_completion_tokens")
						}
					} else if string(body[tokenKey]) != fmt.Sprint(limit) {
						t.Errorf("token ceiling changed: %s", body[tokenKey])
					}
					w.Header().Set("Content-Type", "application/json")
					if driver == "anthropic" {
						input := map[string]any{}
						_ = json.Unmarshal([]byte(validResult), &input)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "fixture", "type": "message", "role": "assistant", "model": "fixture",
							"content":     []any{map[string]any{"type": "tool_use", "id": "final", "name": "submit_translation", "input": input}},
							"stop_reason": "tool_use", "usage": map[string]int{"input_tokens": 10, "output_tokens": 10},
						})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "fixture", "object": "chat.completion", "model": "fixture",
							"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": validResult}}},
						})
					}
				}))
				defer server.Close()
				cfg := config.Defaults().LLM
				cfg.Enabled, cfg.Driver, cfg.Model, cfg.BaseURL, cfg.APIKeyEnv = true, driver, "fixture", server.URL, "TOKEN_BUDGET_FIXTURE_KEY"
				cfg.SystemPrompt, cfg.MaxToolRounds, cfg.MaxOutputTokens = "Translate the supplied text.", 0, limit
				if driver == "anthropic" {
					cfg.OutputStrategy = "terminal_tool"
				}
				provider, err := New(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
					t.Fatal(err)
				}
				if calls != 1 {
					t.Fatalf("expected one generation request; got %d", calls)
				}
			})
		}
	}
}
