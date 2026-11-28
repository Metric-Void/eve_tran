package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDotEnvBesideConfig(t *testing.T) {
	t.Setenv("EVE_TRAN_DOTENV", "1")
	const name = "EVE_TRAN_DOTENV_TEST_CREDENTIAL"
	t.Setenv(name, "cleanup-marker")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(name+"='fake-test-key'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := LoadDotEnv(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	if os.Getenv(name) != "fake-test-key" {
		t.Fatal("credential was not loaded from the configuration directory")
	}
}

func TestDotEnvPreservesEnvironment(t *testing.T) {
	t.Setenv("EVE_TRAN_DOTENV", "1")
	const name = "EVE_TRAN_DOTENV_EXISTING"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(name+"=file-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"process-value", ""} {
		t.Setenv(name, value)
		if err := LoadDotEnv(filepath.Join(dir, "config.yaml")); err != nil || os.Getenv(name) != value {
			t.Fatal("dotenv must not overwrite an existing process variable")
		}
	}
}

func TestDotEnvOptionalDisabledAndRedacted(t *testing.T) {
	t.Setenv("EVE_TRAN_DOTENV", "1")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := LoadDotEnv(path); err != nil {
		t.Fatal("missing .env must be optional")
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("KEY=\"private-value-with-unclosed-quote\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := LoadDotEnv(path)
	if err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatal("dotenv parse errors must be redacted")
	}
	t.Setenv("EVE_TRAN_DOTENV", "0")
	if err := LoadDotEnv(path); err != nil {
		t.Fatal("disabled dotenv loading should not read a malformed file")
	}
}
