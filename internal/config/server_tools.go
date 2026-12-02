package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ServerTools is opt-in and independent of the local glossary tool budgets.
type ServerTools struct {
	Enabled                bool         `yaml:"enabled" json:"enabled"`
	MaxCallsPerTranslation int          `yaml:"max_calls_per_translation" json:"max_calls_per_translation"`
	Tools                  []ServerTool `yaml:"tools" json:"tools"`
}

type ServerTool struct {
	Type       string         `yaml:"type" json:"type"`
	Parameters map[string]any `yaml:"parameters,omitempty" json:"parameters,omitempty"`
}

func (s ServerTools) Budget() int {
	if s.MaxCallsPerTranslation == 0 {
		return 2
	}
	return s.MaxCallsPerTranslation
}

func (s ServerTools) Validate(driver string) error {
	if s.MaxCallsPerTranslation < 0 {
		return errors.New("llm.server_tools.max_calls_per_translation must be positive (or omitted for 2)")
	}
	if s.Enabled && (driver != "openrouter" || len(s.Tools) == 0) {
		return errors.New("enabled llm.server_tools requires the openrouter driver and at least one tool")
	}
	seen := map[string]bool{}
	for _, tool := range s.Tools {
		if seen[tool.Type] {
			return errors.New("llm.server_tools contains a duplicate tool type")
		}
		seen[tool.Type] = true
		allowed := map[string]bool{}
		switch tool.Type {
		case "openrouter:datetime":
			allowed["timezone"] = true
			if value, ok := tool.Parameters["timezone"]; ok {
				zone, valid := value.(string)
				if !valid {
					return errors.New("datetime timezone must be an IANA timezone string")
				}
				if _, err := time.LoadLocation(zone); err != nil {
					return errors.New("invalid datetime timezone")
				}
			}
		case "openrouter:web_fetch":
			for _, key := range []string{"engine", "max_uses", "max_content_tokens", "allowed_domains", "blocked_domains"} {
				allowed[key] = true
			}
			if value, ok := tool.Parameters["engine"]; ok {
				engine, valid := value.(string)
				if !valid || engine != "exa" && engine != "openrouter" && engine != "parallel" && engine != "firecrawl" {
					return errors.New("web_fetch requires exa, openrouter, parallel or firecrawl; native/auto cannot enforce the server-tool budget reliably")
				}
			}
			for _, key := range []string{"max_uses", "max_content_tokens"} {
				if value, ok := tool.Parameters[key]; ok {
					raw, _ := json.Marshal(value)
					var n int
					if json.Unmarshal(raw, &n) != nil || n < 1 {
						return fmt.Errorf("web_fetch %s must be a positive integer", key)
					}
				}
			}
			for _, key := range []string{"allowed_domains", "blocked_domains"} {
				if value, ok := tool.Parameters[key]; ok {
					raw, _ := json.Marshal(value)
					var domains []string
					if json.Unmarshal(raw, &domains) != nil || domains == nil {
						return fmt.Errorf("web_fetch %s must be a list of domains", key)
					}
					for _, domain := range domains {
						if domain == "" {
							return fmt.Errorf("web_fetch %s contains an empty domain", key)
						}
					}
				}
			}
		case "openrouter:web_search":
			for _, key := range []string{"engine", "mode", "max_results", "max_uses", "max_total_results", "search_context_size", "max_characters", "allowed_domains", "excluded_domains"} {
				allowed[key] = true
			}
			engine := "exa"
			if value, ok := tool.Parameters["engine"]; ok {
				var valid bool
				engine, valid = value.(string)
				if !valid {
					return errors.New("web_search engine must be a string")
				}
			}
			switch engine {
			case "exa", "parallel", "perplexity", "firecrawl":
			default:
				return errors.New("web_search requires exa, parallel, perplexity or firecrawl; native/auto cannot enforce the server-tool budget reliably")
			}
			for _, key := range []string{"allowed_domains", "excluded_domains"} {
				if value, ok := tool.Parameters[key]; ok {
					raw, _ := json.Marshal(value)
					var domains []string
					if json.Unmarshal(raw, &domains) != nil || domains == nil {
						return fmt.Errorf("web_search %s must be a list of domains", key)
					}
					for _, domain := range domains {
						if domain == "" {
							return fmt.Errorf("web_search %s contains an empty domain", key)
						}
					}
				}
			}
			if engine != "exa" && tool.Parameters["allowed_domains"] != nil && tool.Parameters["excluded_domains"] != nil {
				return errors.New("selected web_search engine cannot combine allowed_domains and excluded_domains")
			}
			for _, key := range []string{"max_results", "max_uses", "max_total_results", "max_characters"} {
				if value, ok := tool.Parameters[key]; ok {
					raw, _ := json.Marshal(value)
					var n int
					if json.Unmarshal(raw, &n) != nil || n < 1 {
						return fmt.Errorf("web_search %s must be a positive integer", key)
					}
					if key == "max_results" && (n > 25 || engine == "perplexity" && n > 20) || key == "max_characters" && n > 100000 {
						return fmt.Errorf("web_search %s exceeds the engine limit", key)
					}
				}
			}
			if value, ok := tool.Parameters["search_context_size"]; ok && value != "low" && value != "medium" && value != "high" {
				return errors.New("web_search search_context_size must be low, medium or high")
			}
			if value, ok := tool.Parameters["mode"]; ok {
				mode, valid := value.(string)
				validMode := engine == "exa" && (mode == "instant" || mode == "fast" || mode == "auto" || mode == "deep-lite" || mode == "deep" || mode == "deep-reasoning") ||
					engine == "parallel" && (mode == "turbo" || mode == "fast" || mode == "basic" || mode == "advanced")
				if !valid || !validMode {
					return errors.New("unsupported web_search mode for selected engine")
				}
			}
		default:
			return fmt.Errorf("unsupported server tool %q; supported: openrouter:web_search, openrouter:web_fetch, openrouter:datetime", tool.Type)
		}
		for key := range tool.Parameters {
			if !allowed[key] {
				return fmt.Errorf("unsupported %s parameter %q", tool.Type, key)
			}
		}
	}
	return nil
}
