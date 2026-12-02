package config

import (
	"math"
	"strings"
	"testing"
)

func TestLLMBudgetsAcceptUnlimitedAndAnyPositiveValue(t *testing.T) {
	for _, value := range []int{-1, 1, 100000, math.MaxInt} {
		cfg := Defaults().LLM
		cfg.MaxOutputTokens = value
		cfg.MaxToolRounds, cfg.MaxToolCalls, cfg.OutputRepairAttempts = value, value, value
		if err := cfg.Validate(); err != nil {
			t.Errorf("budget %d rejected: %v", value, err)
		}
	}
	cfg := Defaults().LLM
	cfg.MaxToolRounds, cfg.MaxToolCalls, cfg.OutputRepairAttempts = 0, 0, 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled tools/repairs rejected: %v", err)
	}
}

func TestInvalidBudgetsIdentifyTheSetting(t *testing.T) {
	for _, check := range []struct {
		field string
		set   func(*LLM)
	}{
		{"max_output_tokens", func(c *LLM) { c.MaxOutputTokens = 0 }},
		{"max_output_tokens", func(c *LLM) { c.MaxOutputTokens = -2 }},
		{"max_tool_rounds", func(c *LLM) { c.MaxToolRounds = -2 }},
		{"max_tool_calls", func(c *LLM) { c.MaxToolCalls = -2 }},
		{"output_repair_attempts", func(c *LLM) { c.OutputRepairAttempts = -2 }},
	} {
		cfg := Defaults().LLM
		check.set(&cfg)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), check.field) {
			t.Errorf("missing actionable error for %s: %v", check.field, err)
		}
	}
}

func TestReasoningWithUnlimitedOutputBudget(t *testing.T) {
	r := Reasoning{BudgetTokens: 4096}
	if err := r.Validate("anthropic", -1); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate("anthropic", 4096); err == nil {
		t.Fatal("finite output must still exceed the reasoning budget")
	}
}
