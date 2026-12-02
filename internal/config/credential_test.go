package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredentialErrorsDistinguishSourcesWithoutSecretValues(t *testing.T) {
	const name = "EVE_TRAN_CREDENTIAL_DIAGNOSTIC_FIXTURE"
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	if _, err := Secret(name, "", true); err == nil ||
		!strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("missing environment variable diagnosis: %v", err)
	}
	t.Setenv(name, " \t ")
	if _, err := Secret(name, "", true); err == nil ||
		!strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "is empty") {
		t.Fatalf("empty environment variable diagnosis: %v", err)
	}
	t.Setenv(name, "fixture-secret-never-echo\nsecond-secret-line")
	if _, err := Secret(name, "", true); err == nil ||
		strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "second-secret") {
		t.Fatalf("credential content was exposed or accepted: %v", err)
	}
	path := filepath.Join(t.TempDir(), "private-credential-filename")
	if err := os.WriteFile(path, []byte(" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Secret("", path, true); err == nil ||
		!strings.Contains(err.Error(), "file is empty") || strings.Contains(err.Error(), path) ||
		strings.Contains(err.Error(), "private-credential-filename") {
		t.Fatalf("empty credential file diagnosis: %v", err)
	}
	if _, err := Secret("", "", true); err == nil || !strings.Contains(err.Error(), "no credential source") {
		t.Fatalf("unspecified credential source diagnosis: %v", err)
	}
	if value, err := Secret("", "", false); value != "" || err != nil {
		t.Fatal("optional unauthenticated provider should remain supported")
	}
}

func TestInvalidCredentialSourceIsNotEchoed(t *testing.T) {
	const accidentalToken = "sk-fixture-private-token"
	if _, err := Secret(accidentalToken, "", true); err == nil ||
		strings.Contains(err.Error(), accidentalToken) {
		t.Fatal("invalid credential-source name was exposed or accepted")
	}
}
