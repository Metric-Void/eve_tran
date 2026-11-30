package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemPromptLoadsFromYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	source := "llm:\n  system_prompt: |\n    Translate EVE articles.\n    Use a formal tone.\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.LLM.SystemPrompt != "Translate EVE articles.\nUse a formal tone.\n" {
		t.Fatalf("multiline prompt: %q %v", cfg.LLM.SystemPrompt, err)
	}
}

func TestEnabledLLMRequiresBoundedSystemPrompt(t *testing.T) {
	cfg := Defaults().LLM
	cfg.Enabled, cfg.Model, cfg.APIKeyEnv = true, "fixture", "FIXTURE_KEY"
	for _, prompt := range []string{"", " \n\t", "bad\x00prompt", "\xff", strings.Repeat("中", 32001)} {
		cfg.SystemPrompt = prompt
		if err := cfg.Validate(); err == nil {
			t.Error("invalid or missing system prompt accepted")
		}
	}
	cfg.SystemPrompt = strings.Repeat("中", 32000)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("prompt budget must count Unicode characters: %v", err)
	}
	cfg.Enabled, cfg.SystemPrompt = false, ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled-provider templates should not require a prompt: %v", err)
	}
}
