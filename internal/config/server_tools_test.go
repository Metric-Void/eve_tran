package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestServerToolsConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, driver, data string
		bad                bool
	}{
		{"disabled", "openai", "enabled: false", false},
		{"wrong_driver", "openai", "enabled: true\ntools: [{type: 'openrouter:datetime'}]", true},
		{"empty", "openrouter", "enabled: true", true},
		{"negative_budget", "openrouter", "max_calls_per_translation: -1", true},
		{"datetime", "openrouter", "enabled: true\ntools: [{type: 'openrouter:datetime', parameters: {timezone: UTC}}]", false},
		{"bad_zone", "openrouter", "tools: [{type: 'openrouter:datetime', parameters: {timezone: Bad/Zone}}]", true},
		{"unknown", "openrouter", "tools: [{type: 'openrouter:shell'}]", true},
		{"duplicate", "openrouter", "tools: [{type: 'openrouter:datetime'}, {type: 'openrouter:datetime'}]", true},
		{"all_domains", "openrouter", "enabled: true\ntools: [{type: 'openrouter:web_search', parameters: {max_results: 3}}]", false},
		{"blacklist", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {excluded_domains: [example.org]}}]", false},
		{"both_exa", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: exa, allowed_domains: [example.org], excluded_domains: [bad.example.org]}}]", false},
		{"both_parallel", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: parallel, allowed_domains: [example.org], excluded_domains: [bad.example.org]}}]", true},
		{"native", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: native}}]", true},
		{"auto", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: auto}}]", true},
		{"bad_domains", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {allowed_domains: example.org}}]", true},
		{"bad_count", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {max_results: 1.5}}]", true},
		{"over_count", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: perplexity, max_results: 21}}]", true},
		{"bad_mode", "openrouter", "tools: [{type: 'openrouter:web_search', parameters: {engine: parallel, mode: deep}}]", true},
		{"unknown_parameter", "openrouter", "tools: [{type: 'openrouter:datetime', parameters: {max_tool_calls: 100}}]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg ServerTools
			if err := yaml.Unmarshal([]byte(tc.data), &cfg); err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(tc.driver); (err != nil) != tc.bad {
				t.Fatalf("Validate()=%v, want error %t", err, tc.bad)
			}
		})
	}
	cfg := Defaults().LLM
	if cfg.ServerTools.Enabled || cfg.ServerTools.Budget() != 2 {
		t.Fatal("server tools must default off, with a two-step opt-in budget")
	}
	for _, key := range []string{"max_tool_calls", "stop_server_tools_when", "tools"} {
		cfg.ExtraBody = map[string]any{key: 100}
		if cfg.Validate() == nil {
			t.Fatalf("extra_body bypassed managed %s", key)
		}
	}
}
