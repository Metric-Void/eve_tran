package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDebugRespectsEmbeddingConfigAndEphemeralKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const source = "database:\n  enabled: true\nembedding:\n  enabled: true\n  endpoint: http://localhost/embeddings\n  model: fixture\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVE_TRAN_DEBUG", "1")
	key := "local-debug-client-key-32-characters-long"
	t.Setenv("EVE_TRAN_DEBUG_API_KEY", key)
	// The removed switch cannot override YAML, even if left in an old environment.
	t.Setenv("EVE_TRAN_DEBUG_ALLOW_EMBEDDINGS", "0")
	cfg, err := Load(path)
	if err != nil || !cfg.Debug.Enabled || !cfg.Embedding.Enabled || len(cfg.APIKeys) != 1 {
		t.Fatalf("debug must respect embedding.enabled: enabled=%t error=%v", cfg.Embedding.Enabled, err)
	}
	if cfg.APIKeys[0].Scope != "shared" || cfg.APIKeys[0].SHA256 == key {
		t.Fatal("debug key must be hashed and shared-only")
	}
	data, _ := os.ReadFile(path)
	if string(data) != source {
		t.Fatal("debug override modified real configuration")
	}
	disabled := "embedding:\n  enabled: false\n"
	if err := os.WriteFile(path, []byte(disabled), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVE_TRAN_DEBUG_ALLOW_EMBEDDINGS", "1")
	if cfg, err := Load(path); err != nil || cfg.Embedding.Enabled {
		t.Fatalf("environment must not enable embeddings disabled in YAML: %v", err)
	}
}

func TestReasoningValidation(t *testing.T) {
	for _, test := range []struct {
		driver    string
		reasoning Reasoning
	}{
		{"openai", Reasoning{BudgetTokens: 1024}},
		{"anthropic", Reasoning{Enabled: boolValue(true)}},
		{"anthropic", Reasoning{BudgetTokens: 512}},
		{"anthropic", Reasoning{Effort: "high"}},
		{"openrouter", Reasoning{Effort: "imaginary"}},
		{"openrouter", Reasoning{Effort: "low", BudgetTokens: 1024}},
		{"openrouter", Reasoning{BudgetTokens: 4096}},
		{"openrouter", Reasoning{Enabled: boolValue(false), IncludeInTrace: true}},
	} {
		cfg := Defaults().LLM
		cfg.Driver, cfg.Reasoning = test.driver, test.reasoning
		if err := cfg.Validate(); err == nil {
			t.Errorf("invalid reasoning configuration accepted: %s", test.driver)
		}
	}
	cfg := Defaults().LLM
	cfg.Reasoning = Reasoning{Enabled: boolValue(false)}
	cfg.ExtraBody = map[string]any{"reasoning": map[string]any{"enabled": true}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("ambiguous first-class/extra_body reasoning controls accepted")
	}
}
func boolValue(value bool) *bool { return &value }

func TestDebugListenerRequiresExplicitRemoteOptIn(t *testing.T) {
	cfg := Defaults()
	cfg.Debug.Enabled = true
	cfg.Debug.Address = "0.0.0.0:8081"
	if err := cfg.Validate(); err == nil {
		t.Fatal("public debug listener accepted without opt-in")
	}
	cfg.Debug.AllowNonLoopback = true
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}
