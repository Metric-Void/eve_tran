package translation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func boolean(value bool) *bool                                            { return &value }

func endpoint(native, tools, force bool) map[string]any {
	params := []string{}
	if native {
		params = append(params, "structured_outputs", "response_format")
	}
	if tools {
		params = append(params, "tools", "tool_choice")
	}
	return map[string]any{"provider_name": "Fixture", "tag": "fixture/test", "status": 0,
		"supported_parameters": params, "supports_tool_choice": map[string]bool{"function": force}}
}

func TestAutomaticCapabilityPreference(t *testing.T) {
	for _, test := range []struct {
		name         string
		endpoints    []map[string]any
		strategy     string
		tools, force bool
	}{
		{"native with tools", []map[string]any{endpoint(true, true, true)}, "native_json_schema", true, true},
		{"native without tools", []map[string]any{endpoint(true, false, false)}, "native_json_schema", false, false},
		{"tool fallback", []map[string]any{endpoint(false, true, true)}, "terminal_tool", true, true},
		{"tools without forcing", []map[string]any{endpoint(false, true, false)}, "terminal_tool", true, false},
		{"neither", []map[string]any{endpoint(false, false, false)}, "prompt_json", false, false},
		{"native beats tools", []map[string]any{endpoint(false, true, true), endpoint(true, false, false)}, "native_json_schema", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.Defaults().LLM
			cfg.Driver, cfg.Model = "openrouter", "fixture/model"
			cfg.Headers = map[string]string{"X-Private-Route": "must-not-leak"}
			calls := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.String() != "https://openrouter.ai/api/v1/models/fixture/model/endpoints" ||
					r.Header.Get("Authorization") != "" || r.Header.Get("X-Private-Route") != "" {
					t.Error("capability discovery must be a bounded public metadata request")
				}
				data, _ := json.Marshal(map[string]any{"data": map[string]any{"endpoints": test.endpoints}})
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data))), Header: http.Header{}}, nil
			})
			plan, err := resolveOutput(context.Background(), cfg, transport)
			if err != nil || calls != 1 || plan.Strategy != test.strategy || plan.Tools != test.tools ||
				plan.ForcedToolChoice != test.force || !plan.FromMetadata {
				t.Fatalf("selection: %#v err=%v metadata_calls=%d", plan, err, calls)
			}
		})
	}
}

func TestCapabilityOverridesAndFailures(t *testing.T) {
	cfg := config.Defaults().LLM
	cfg.Driver, cfg.Model = "openrouter", "fixture/model"
	cfg.Capabilities = config.Capabilities{NativeJSONSchema: boolean(false), ToolCalling: boolean(false)}
	calls := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("private provider error")), Header: http.Header{}}, nil
	})
	plan, err := resolveOutput(context.Background(), cfg, transport)
	if err != nil || plan.Strategy != "prompt_json" || calls != 0 {
		t.Fatal("complete explicit hints did not avoid discovery")
	}
	cfg.Capabilities = config.Capabilities{}
	if _, err := resolveOutput(context.Background(), cfg, transport); err == nil || calls != 1 || strings.Contains(err.Error(), "private provider error") {
		t.Fatal("metadata failure must fail safely, not trigger generation probes")
	}
	cfg.OutputStrategy = "native_json_schema"
	plan, err = resolveOutput(context.Background(), cfg, transport)
	if err != nil || plan.Strategy != "native_json_schema" || calls != 1 {
		t.Fatal("explicit output override unexpectedly fetched metadata")
	}
	cfg.OutputStrategy = "terminal_tool"
	cfg.Capabilities.ToolCalling = boolean(false)
	if _, err := resolveOutput(context.Background(), cfg, transport); err == nil {
		t.Fatal("tool-less terminal mode accepted")
	}
}

func TestMetadataHonorsEndpointStatusAndProviderFilters(t *testing.T) {
	cfg := config.Defaults().LLM
	cfg.Driver, cfg.Model = "openrouter", "fixture/model"
	native := endpoint(true, true, true)
	native["provider_name"] = "Unavailable"
	native["status"] = -2
	tool := endpoint(false, true, true)
	tool["provider_name"] = "Allowed"
	blocked := endpoint(true, true, true)
	blocked["provider_name"] = "Blocked"
	cfg.ExtraBody = map[string]any{"provider": map[string]any{"only": []any{"Allowed"}, "ignore": []any{"Blocked"}}}
	data, _ := json.Marshal(map[string]any{"data": map[string]any{"endpoints": []any{native, blocked, tool}}})
	plan, err := resolveOutput(context.Background(), cfg, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data))), Header: http.Header{}}, nil
	}))
	if err != nil || plan.Strategy != "terminal_tool" {
		t.Fatalf("ineligible native endpoint chosen: %#v %v", plan, err)
	}
}

func TestToollessHTTPModelsKeepUpfrontRetrieval(t *testing.T) {
	for _, native := range []bool{true, false} {
		for _, valid := range []bool{true, false} {
			t.Run(map[bool]string{true: "native", false: "prompt"}[native]+map[bool]string{true: " valid", false: " invalid"}[valid], func(t *testing.T) {
				t.Setenv("FIXTURE_MODEL_KEY", "not-a-real-key")
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body["tools"] != nil || body["tool_choice"] != nil {
						t.Error("tool-less provider received tool fields")
					}
					if (body["response_format"] != nil) != native {
						t.Error("wrong native/prompt response mode")
					}
					raw, _ := json.Marshal(body["messages"])
					if !strings.Contains(string(raw), "乌鸦级") {
						t.Error("upfront retrieval was removed with callable tools")
					}
					if !native && !strings.Contains(string(raw), "additionalProperties") {
						t.Error("JSON schema not supplied in prompt-only compatibility mode")
					}
					text := validResult
					if !valid {
						text = "not JSON"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "fixture", "object": "chat.completion", "model": "fixture",
						"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
							"message": map[string]any{"role": "assistant", "content": text}}},
					})
				}))
				defer server.Close()
				cfg := config.Defaults().LLM
				cfg.Enabled, cfg.Driver, cfg.BaseURL, cfg.Model, cfg.APIKeyEnv = true, "openai", server.URL, "fixture", "FIXTURE_MODEL_KEY"
				cfg.SystemPrompt = "Translate using the supplied terminology."
				cfg.Capabilities = config.Capabilities{NativeJSONSchema: boolean(native), ToolCalling: boolean(false)}
				provider, err := New(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				result, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"},
					[]glossary.Term{{ID: "ship", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}}})
				if calls != 1 || (err == nil) != valid || (valid && result.Text != "乌鸦级") {
					t.Fatalf("tool-less result: %#v %v calls=%d", result, err, calls)
				}
			})
		}
	}
}

type plainModel struct{ wrapped *fakeModel }

func (p plainModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return p.wrapped.Generate(ctx, messages, opts...)
}
func (p plainModel) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return p.wrapped.Stream(ctx, messages, opts...)
}

func TestAdapterWithoutToolInterfaceAndUnexpectedTools(t *testing.T) {
	for _, tools := range []bool{false, true} {
		message := &schema.Message{Role: schema.Assistant, Content: validResult}
		if tools {
			message.ToolCalls = []schema.ToolCall{{ID: "lookup", Function: schema.FunctionCall{Name: "search_terms", Arguments: `{"query":"Raven"}`}}}
		}
		fake := &fakeModel{responses: []*schema.Message{message}}
		provider := &Eino{model: plainModel{fake}, settings: config.Defaults().LLM,
			plan: &OutputPlan{Strategy: "native_json_schema", Tools: false}}
		_, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil)
		if (err == nil) == tools {
			t.Fatalf("tool-less adapter safety: unexpected_tools=%t err=%v", tools, err)
		}
	}
}

func TestTerminalWithoutForcedToolChoice(t *testing.T) {
	fake := &fakeModel{responses: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{finalTool("final", validResult)}}}}
	cfg := config.Defaults().LLM
	cfg.MaxToolRounds = 0
	provider := &Eino{model: fake, settings: cfg, plan: &OutputPlan{Strategy: "terminal_tool", Tools: true, ForcedToolChoice: false}}
	if _, err := provider.Translate(context.Background(), Request{Text: "Raven", TargetLanguage: "zh"}, nil); err != nil {
		t.Fatal(err)
	}
	if fake.options[0].ToolChoice != nil {
		t.Fatal("unsupported forced-tool parameter was sent")
	}
}
