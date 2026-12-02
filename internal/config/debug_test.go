package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDebugEphemeralKeyDoesNotModifyConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const source = "database:\n  enabled: true\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVE_TRAN_DEBUG", "1")
	key := "local-debug-client-key-32-characters-long"
	t.Setenv("EVE_TRAN_DEBUG_API_KEY", key)
	cfg, err := Load(path)
	if err != nil || !cfg.Debug.Enabled || len(cfg.APIKeys) != 1 {
		t.Fatalf("debug key configuration failed: %v", err)
	}
	if len(cfg.APIKeys[0].AssignedScopes()) != 0 || cfg.APIKeys[0].SHA256 == key {
		t.Fatal("debug key must be hashed and have no implicit glossary access")
	}
	data, _ := os.ReadFile(path)
	if string(data) != source {
		t.Fatal("debug override modified real configuration")
	}
}

func TestDebugKeyUsesOnlyConfiguredScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "debug:\n  enabled: true\n  scopes: [b, a, b]\nglossaries:\n  a: a.csv\n  b: b.csv\n  shared: common.csv\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVE_TRAN_DEBUG_API_KEY", "local-debug-client-key-32-characters-long")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	scopes := cfg.APIKeys[0].AssignedScopes()
	if len(scopes) != 2 || scopes[0] != "a" || scopes[1] != "b" {
		t.Fatalf("unexpected debug grants: %v", scopes)
	}
	cfg.Debug.Scopes = []string{"unknown"}
	if cfg.Validate() == nil {
		t.Fatal("unconfigured debug scope accepted")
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
