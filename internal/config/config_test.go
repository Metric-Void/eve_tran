package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRelativePathsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("glossaries:\n  shared: words.csv\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Glossaries["shared"] != filepath.Join(dir, "words.csv") ||
		cfg.Server.MaxBodyBytes != 65536 || cfg.LLM.MaxToolCalls != 6 || cfg.LLM.OutputStrategy != "auto" {
		t.Fatalf("unexpected configuration: %#v", cfg)
	}
}

func TestRejectInvalidConfiguration(t *testing.T) {
	for _, content := range []string{
		"unknown: true\n",
		"embedding:\n  enabled: true\n",
		"embedding:\n  dimensions: 0\n",
		"embedding:\n  dimensions: 16001\n",
		"embedding:\n  batch_size: 129\n",
		"embedding:\n  max_batches: 0\n",
		"embedding:\n  preprocessing: unknown\n",
		"embedding:\n  endpoint: https://secret@example.com/embeddings\n",
		"embedding:\n  api_key_env: sk-accidental-key\n",
		"sde:\n  enabled: true\n",
		"sde:\n  tables: [npcStations]\n",
		"sde:\n  tables: [types, types]\n",
		"sde:\n  poll_interval: 1s\n",
		"sde:\n  max_records: 0\n",
		"sde:\n  manifest_url: https://secret@example.com/latest/\n",
		"llm:\n  driver: imaginary\n",
		"llm:\n  enabled: true\n",
		"llm:\n  api_key_env: sk-secret-example\n",
		"rerank:\n  enabled: true\n",
		"rerank:\n  candidate_limit: 2\n  top_n: 3\n",
		"rerank:\n  enabled: true\n  model: test\n  endpoint: https://secret@example.com/rerank\n",
		"llm:\n  extra_body:\n    tools: []\n",
		"llm:\n  headers:\n    Authorization: secret\n",
		"llm:\n  base_url: https://user:secret@example.com\n",
		"glossaries:\n  ../alice: words.csv\n",
		"api_keys:\n  - id: alice\n    sha256: plaintext\n    scope: shared\n",
		"server:\n  max_body_bytes: 1\n",
		"server:\n  address: :8080\n---\nllm: {}\n",
	} {
		t.Run(strings.ReplaceAll(content, "\n", " "), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}

func TestCredentialFileAndEnvironmentValidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "key")
	if err := os.WriteFile(file, []byte("not-a-real-provider-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("llm:\n  api_key_file: key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.LLM.APIKeyFile != file {
		t.Fatalf("relative credential file: %v", err)
	}
	value, err := Secret("", cfg.LLM.APIKeyFile, true)
	if err != nil || value != "not-a-real-provider-key" {
		t.Fatal("credential file was not resolved")
	}
	if _, err := Secret("MISSING_EVE_TEST_CREDENTIAL", "", true); err == nil {
		t.Fatal("missing required credential was accepted")
	}
}
