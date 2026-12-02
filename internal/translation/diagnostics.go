package translation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"

	"github.com/cloudwego/eino-ext/components/model/claude"
	"github.com/cloudwego/eino/schema"
)

func (e *Eino) DebugInfo() any {
	return map[string]any{"driver": e.settings.Driver, "model": e.settings.Model,
		"output": e.OutputPlan(), "reasoning": e.settings.Reasoning,
		"native_schema_scope": "final_turn_only", "direct_json_validation": "local",
		"server_tools": e.settings.ServerTools,
		"temperature":  e.settings.Temperature, "top_p": e.settings.TopP, "top_k": e.settings.TopK,
		"max_output_tokens": e.settings.MaxOutputTokens, "max_tool_rounds": e.settings.MaxToolRounds,
		"max_tool_calls": e.settings.MaxToolCalls, "output_repair_attempts": e.settings.OutputRepairAttempts}
}

func (e *Eino) TraceSecrets(ctx context.Context) {
	debugtrace.Secrets(ctx, e.secrets...)
	failurelog.Secrets(ctx, e.secrets...)
}

func (e *Eino) diagnosticMessages(messages []*schema.Message) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		item := map[string]any{"role": message.Role, "content": message.Content}
		if len(message.ToolCalls) > 0 {
			item["tool_calls"] = message.ToolCalls
		}
		if message.ToolCallID != "" {
			item["tool_call_id"] = message.ToolCallID
		}
		reasoning := message.ReasoningContent
		if reasoning == "" {
			reasoning, _ = claude.GetThinking(message)
		}
		item["reasoning_returned"] = reasoning != ""
		if e.settings.Reasoning.IncludeInTrace && reasoning != "" {
			item["provider_returned_reasoning"] = reasoning
		}
		out = append(out, item)
	}
	return out
}

func traceValidation(ctx context.Context, result Result, err error) {
	if err != nil {
		debugtrace.Add(ctx, "validation", map[string]any{"valid": false, "error": err.Error()})
	} else {
		debugtrace.Add(ctx, "validation", map[string]any{"valid": true, "result": result})
	}
}

// HTTP diagnostics capture status, numeric usage/cost, and error messages only.
// They never record request headers, URLs, raw HTTP bodies, or provider extras.
type diagnosticTransport struct{ base http.RoundTripper }

func (t diagnosticTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	start := time.Now()
	failurelog.BeginHTTP(request.Context(), "llm")
	response, err := t.base.RoundTrip(request)
	if err != nil {
		failurelog.NetworkError(request.Context(), "llm", err)
		debugtrace.Add(request.Context(), "provider.http", map[string]any{"error": "request_failed", "duration_ms": time.Since(start).Milliseconds()})
		return response, err
	}
	failurelog.ObserveResponse(request.Context(), "llm", response)
	if !debugtrace.Enabled(request.Context()) {
		return response, nil
	}
	response.Body = &diagnosticBody{ReadCloser: response.Body, ctx: request.Context(), status: response.StatusCode, start: start}
	return response, nil
}

type diagnosticBody struct {
	io.ReadCloser
	ctx      context.Context
	status   int
	start    time.Time
	mu       sync.Mutex
	once     sync.Once
	data     []byte
	overflow bool
}

func (b *diagnosticBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	if !b.overflow && len(b.data)+n <= 2<<20 {
		b.data = append(b.data, p[:n]...)
	} else if n > 0 {
		b.overflow = true
		b.data = nil
	}
	b.mu.Unlock()
	if err != nil {
		b.finish()
	}
	return n, err
}
func (b *diagnosticBody) Close() error { err := b.ReadCloser.Close(); b.finish(); return err }
func (b *diagnosticBody) finish() {
	b.once.Do(func() {
		b.mu.Lock()
		data := append([]byte{}, b.data...)
		overflow := b.overflow
		b.mu.Unlock()
		event := map[string]any{"status": b.status, "duration_ms": time.Since(b.start).Milliseconds()}
		var body struct {
			Usage map[string]any `json:"usage"`
			Error struct {
				Code    any    `json:"code"`
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		if !overflow && json.Unmarshal(data, &body) == nil {
			// Numeric leaves only, including nested reasoning-token/cost details.
			var numeric func(map[string]any) map[string]any
			numeric = func(input map[string]any) map[string]any {
				out := map[string]any{}
				for key, value := range input {
					switch value := value.(type) {
					case float64:
						out[key] = value
					case map[string]any:
						out[key] = numeric(value)
					}
				}
				return out
			}
			if body.Usage != nil {
				event["usage"] = numeric(body.Usage)
			}
			if b.status >= 400 {
				event["error"] = body.Error
			}
		} else {
			event["metadata_unavailable"] = true
		}
		debugtrace.Add(b.ctx, "provider.http", event)
	})
}
