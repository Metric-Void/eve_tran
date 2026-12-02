package translation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"
)

// A run belongs to one Translate call, never to the shared provider/client.
type serverToolRun struct {
	settings   config.ServerTools
	used       int
	references []serverToolReference
}

type serverToolReference struct {
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

func (s *serverToolRun) remaining() int {
	if !s.settings.Enabled {
		return 0
	}
	n := s.settings.Budget() - s.used
	if n < 0 {
		return 0
	}
	return n
}

type serverToolTurn struct {
	run     *serverToolRun
	enabled bool
}
type serverToolContextKey struct{}

// Eino's function-only tool schema cannot express openrouter:* entries. Merge
// those at the wire boundary, preserving the function tools bound by Eino.
// Disabled/finalization/repair calls are left byte-for-byte unchanged.
type serverToolTransport struct{ base http.RoundTripper }

func (t serverToolTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	turn, ok := request.Context().Value(serverToolContextKey{}).(serverToolTurn)
	if !ok || !turn.enabled || turn.run.remaining() == 0 {
		return t.base.RoundTrip(request)
	}
	if !strings.HasSuffix(request.URL.Path, "/chat/completions") {
		return nil, errors.New("server tools require the OpenRouter Chat Completions endpoint")
	}
	if request.Body == nil {
		return nil, errors.New("server-tool request has no body")
	}
	raw, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return nil, errors.New("could not read server-tool request")
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		return nil, errors.New("invalid server-tool request JSON")
	}
	if body["response_format"] != nil || body["output_config"] != nil || body["stop_server_tools_when"] != nil {
		return nil, errors.New("server tools cannot run with native finalization or overridden stop conditions")
	}
	var tools []json.RawMessage
	if value := body["tools"]; value != nil && json.Unmarshal(value, &tools) != nil {
		return nil, errors.New("invalid callable tools array")
	}
	remaining := turn.run.remaining()
	perRequest := min(30, remaining) // OpenRouter's documented per-request maximum.
	for _, tool := range turn.run.settings.Tools {
		parameters := make(map[string]any, len(tool.Parameters)+1)
		for k, v := range tool.Parameters {
			parameters[k] = v
		}
		if tool.Type == "openrouter:web_search" && parameters["engine"] == nil {
			parameters["engine"] = "exa" // Never silently select provider-native execution.
		}
		if tool.Type == "openrouter:web_fetch" && parameters["engine"] == nil {
			parameters["engine"] = "openrouter" // Server-orchestrated, no native-tool accounting gap.
		}
		// Per-backend limits supplement the step-based outer loop, but do not
		// form a strict aggregate cap across mixed/parallel server tools.
		if tool.Type == "openrouter:web_search" || tool.Type == "openrouter:web_fetch" {
			limit := perRequest
			if rawLimit, ok := parameters["max_uses"]; ok {
				encoded, _ := json.Marshal(rawLimit)
				var configured int
				if json.Unmarshal(encoded, &configured) == nil && configured > 0 {
					limit = min(limit, configured)
				}
			}
			parameters["max_uses"] = limit
		}
		data, err := json.Marshal(config.ServerTool{Type: tool.Type, Parameters: parameters})
		if err != nil {
			return nil, errors.New("could not encode configured server tool")
		}
		tools = append(tools, data)
	}
	body["tools"], _ = json.Marshal(tools)
	body["max_tool_calls"], _ = json.Marshal(perRequest)
	// OpenRouter's loop budget is step-based: a parallel batch may execute
	// more individual calls than the requested allowance. Ask for serial calls
	// by default, while respecting an explicit operator override.
	if body["parallel_tool_calls"] == nil {
		body["parallel_tool_calls"] = json.RawMessage("false")
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("could not encode server-tool request")
	}
	clone := request.Clone(request.Context())
	clone.Body = io.NopCloser(bytes.NewReader(encoded))
	clone.ContentLength = int64(len(encoded))
	clone.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(encoded)), nil }
	failurelog.Set(request.Context(), "server_tool_calls", turn.run.used)
	debugtrace.Add(request.Context(), "server_tools.request", map[string]any{
		"tools": turn.run.settings.Tools, "remaining_calls": remaining, "request_max_tool_calls": perRequest,
	})
	response, err := t.base.RoundTrip(clone)
	if err != nil {
		return response, err
	}
	if response == nil {
		return nil, errors.New("provider returned no server-tool response")
	}
	if response.StatusCode != http.StatusOK {
		return response, nil
	}
	// Generate is non-streaming. Inspect the response before the SDK discards
	// OpenRouter-specific aggregate usage, then restore it unchanged for decoding.
	const maxResponseBytes = 16 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	_ = response.Body.Close()
	if err != nil || len(data) > maxResponseBytes {
		return nil, errors.New("could not read bounded server-tool response")
	}
	var result struct {
		Choices []struct {
			Message struct {
				Annotations []struct {
					Type     string              `json:"type"`
					Citation serverToolReference `json:"url_citation"`
				} `json:"annotations"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Details *struct {
				Requested int `json:"tool_calls_requested"`
				Executed  int `json:"tool_calls_executed"`
				Searches  int `json:"web_search_requests"`
			} `json:"server_tool_use_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &result) != nil {
		return nil, errors.New("invalid server-tool response JSON")
	}
	if usage := result.Usage.Details; usage != nil {
		failurelog.Set(request.Context(), "server_tool_usage_requested", usage.Requested)
		failurelog.Set(request.Context(), "server_tool_usage_executed", usage.Executed)
		failurelog.Set(request.Context(), "server_tool_request_allowance", perRequest)
		if usage.Requested < 0 || usage.Executed < 0 || usage.Searches < 0 {
			return nil, errors.New("provider returned negative server-tool usage counters")
		}
		// Charge attempted steps too, including rejected calls; never refund an
		// exhausted allowance merely because a tool failed to execute.
		consumed := max(usage.Requested, usage.Executed)
		if consumed > int(^uint(0)>>1)-turn.run.used {
			return nil, errors.New("provider server-tool usage counter overflow")
		}
		turn.run.used += consumed
		failurelog.Set(request.Context(), "server_tool_calls", turn.run.used)
		if consumed > remaining {
			failurelog.Set(request.Context(), "server_tool_budget_overrun", true)
			slog.WarnContext(request.Context(), "OpenRouter server-tool allowance exceeded; disabling further server tools",
				"request_allowance", perRequest, "requested", usage.Requested, "executed", usage.Executed, "cumulative_calls", turn.run.used)
		}
		debugtrace.Add(request.Context(), "server_tools.usage", map[string]any{
			"requested": usage.Requested, "executed": usage.Executed,
			"web_search_requests": usage.Searches, "remaining_calls": turn.run.remaining(),
		})
	}
	// The SDK drops OpenRouter URL annotations. Preserve exposed reference
	// excerpts for the next client tool round/finalization, not as output text.
	// Hidden server-tool messages themselves are not exposed by this API.
	for _, choice := range result.Choices {
		for _, annotation := range choice.Message.Annotations {
			if annotation.Type == "url_citation" && annotation.Citation.URL != "" {
				turn.run.references = append(turn.run.references, annotation.Citation)
			}
		}
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	return response, nil
}
