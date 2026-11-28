package translation

import "eve-tran/internal/config"

// reasoningFields maps only explicitly configured controls. Provider defaults
// and legacy extra_body settings are unchanged when these controls are absent.
func reasoningFields(cfg config.LLM) map[string]any {
	extra := make(map[string]any, len(cfg.ExtraBody)+1)
	for key, value := range cfg.ExtraBody {
		extra[key] = value
	}
	r := cfg.Reasoning
	if !r.Configured() {
		return extra
	}
	switch cfg.Driver {
	case "openrouter":
		fields := map[string]any{}
		if r.Enabled != nil {
			fields["enabled"] = *r.Enabled
		}
		if r.Effort != "" {
			fields["effort"] = r.Effort
		}
		if r.BudgetTokens > 0 {
			fields["max_tokens"] = r.BudgetTokens
		}
		extra["reasoning"] = fields
		if r.IncludeInTrace {
			extra["include_reasoning"] = true
		}
	case "openai":
		effort := r.Effort
		if r.Enabled != nil && !*r.Enabled {
			effort = "none"
		}
		if effort == "" {
			effort = "medium"
		}
		extra["reasoning_effort"] = effort
	case "anthropic":
		fields := map[string]any{"type": "enabled", "budget_tokens": r.BudgetTokens}
		if r.Enabled != nil && !*r.Enabled {
			fields = map[string]any{"type": "disabled"}
		}
		extra["thinking"] = fields
	}
	return extra
}
