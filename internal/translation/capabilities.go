package translation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"eve-tran/internal/config"
)

// OutputPlan is resolved once when a provider is prepared, not by retrying paid
// generations. Overrides remain available for endpoints with no capability API.
type OutputPlan struct {
	Strategy         string
	Tools            bool
	ForcedToolChoice bool
	FromMetadata     bool
}

func assumedPlan(cfg config.LLM) OutputPlan {
	p := OutputPlan{Strategy: cfg.OutputStrategy, Tools: true, ForcedToolChoice: true}
	if p.Strategy == "" || p.Strategy == "auto" {
		p.Strategy = "native_json_schema"
	}
	return p
}

func resolveOutput(ctx context.Context, cfg config.LLM, transport http.RoundTripper) (OutputPlan, error) {
	p := assumedPlan(cfg)
	native := true
	automatic := cfg.OutputStrategy == "" || cfg.OutputStrategy == "auto"
	base := cfg.BaseURL
	if base == "" {
		base = "https://openrouter.ai/api/v1"
	}
	u, err := url.Parse(base)
	// Never send credentials or configured custom headers to public metadata.
	// Other OpenAI-compatible services have no portable capability endpoint.
	if automatic && (cfg.Capabilities.NativeJSONSchema == nil || cfg.Capabilities.ToolCalling == nil) &&
		cfg.Driver == "openrouter" && err == nil &&
		u.Scheme == "https" && u.Hostname() == "openrouter.ai" && (u.Port() == "" || u.Port() == "443") {
		var discovered OutputPlan
		discovered, native, err = discoverOpenRouter(ctx, cfg, u, transport)
		if err != nil {
			return OutputPlan{}, err // Don't guess/downgrade after metadata failures.
		}
		p = discovered
	}
	if cfg.Capabilities.NativeJSONSchema != nil {
		native = *cfg.Capabilities.NativeJSONSchema
	}
	if cfg.Capabilities.ToolCalling != nil {
		p.Tools = *cfg.Capabilities.ToolCalling
	}
	if cfg.Capabilities.ForcedToolChoice != nil {
		p.ForcedToolChoice = *cfg.Capabilities.ForcedToolChoice
	}
	if automatic {
		switch {
		case native:
			p.Strategy = "native_json_schema"
		case p.Tools:
			p.Strategy = "terminal_tool"
		default:
			p.Strategy = "prompt_json"
		}
	}
	if p.Strategy == "terminal_tool" && !p.Tools {
		return OutputPlan{}, errors.New("terminal output requires tool calling; use auto for tool-less models")
	}
	if p.Strategy == "native_json_schema" && !native {
		return OutputPlan{}, errors.New("native structured output is disabled by the capability hints")
	}
	if p.Strategy == "prompt_json" {
		// The last-resort compatibility mode is locally strict but not enforced
		// by the provider. It never permits callable tools.
		p.Tools = false
		slog.Warn("using locally validated JSON output without provider schema enforcement or tool calls")
	}
	if !p.Tools {
		p.ForcedToolChoice = false
	}
	slog.Debug("LLM output resolved", "strategy", p.Strategy, "tool_calling", p.Tools, "metadata", p.FromMetadata)
	return p, nil
}

func discoverOpenRouter(ctx context.Context, cfg config.LLM, base *url.URL, transport http.RoundTripper) (OutputPlan, bool, error) {
	location := *base
	location.Path = strings.TrimRight(base.Path, "/") + "/models/" + cfg.Model + "/endpoints"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return OutputPlan{}, false, errors.New("could not construct model capability request")
	}
	client := &http.Client{Timeout: min(cfg.Timeout, 10*time.Second), Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return OutputPlan{}, false, ctx.Err()
		}
		return OutputPlan{}, false, errors.New("model capability lookup failed or timed out")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return OutputPlan{}, false, errors.New("model capability metadata is unavailable; no generation attempted")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return OutputPlan{}, false, errors.New("model capability metadata exceeds budget")
	}
	var metadata struct {
		Data struct {
			Endpoints []struct {
				Provider   string          `json:"provider_name"`
				Tag        string          `json:"tag"`
				Status     int             `json:"status"`
				Parameters []string        `json:"supported_parameters"`
				ToolChoice map[string]bool `json:"supports_tool_choice"`
			} `json:"endpoints"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &metadata) != nil {
		return OutputPlan{}, false, errors.New("invalid model capability metadata")
	}
	best, native, score := OutputPlan{}, false, -1
	for _, endpoint := range metadata.Data.Endpoints {
		if endpoint.Status != 0 || endpoint.Provider == "" || endpoint.Parameters == nil ||
			!allowedProvider(cfg, endpoint.Provider, endpoint.Tag) {
			continue
		}
		params := map[string]bool{}
		for _, param := range endpoint.Parameters {
			params[param] = true
		}
		hasNative := params["structured_outputs"]
		candidate := OutputPlan{
			Tools: params["tools"], FromMetadata: true,
			ForcedToolChoice: params["tool_choice"] &&
				(endpoint.ToolChoice == nil || endpoint.ToolChoice["function"]),
		}
		rank := 0
		if hasNative {
			rank += 4
		}
		if candidate.Tools {
			rank += 2
		}
		if candidate.ForcedToolChoice {
			rank++
		}
		if rank > score {
			best, native, score = candidate, hasNative, rank
		}
	}
	if score < 0 {
		return OutputPlan{}, false, errors.New("no eligible endpoint in model capability metadata")
	}
	return best, native, nil
}

func allowedProvider(cfg config.LLM, provider, tag string) bool {
	options, _ := cfg.ExtraBody["provider"].(map[string]any)
	values := func(key string) []string {
		switch list := options[key].(type) {
		case []string:
			return list
		case []any:
			out := []string{}
			for _, value := range list {
				if text, ok := value.(string); ok {
					out = append(out, text)
				}
			}
			return out
		}
		return nil
	}
	matches := func(name string) bool {
		return strings.EqualFold(name, provider) || strings.EqualFold(name, tag)
	}
	for _, name := range values("ignore") {
		if matches(name) {
			return false
		}
	}
	only := values("only")
	for _, name := range only {
		if matches(name) {
			return true
		}
	}
	return len(only) == 0
}
