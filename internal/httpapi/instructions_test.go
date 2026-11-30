package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/translation"
)

func TestAPIForwardsOptionalTranslationInstructions(t *testing.T) {
	var received []string
	provider := translatorFunc(func(_ context.Context, request translation.Request, _ []glossary.Term) (translation.Result, error) {
		received = append(received, request.Instructions)
		if request.Text != "Raven" || request.TargetLanguage != "zh" {
			t.Fatal("request controls were changed by guidance")
		}
		return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
	})
	handler, _, _ := setupConfigured(t, provider, func(cfg *config.Config) { cfg.Server.MaxBodyBytes = 65536 })
	for _, guidance := range []string{"", "This is a formal article for alliance leadership.", strings.Repeat("中", 2000)} {
		body := map[string]any{"text": "Raven", "target_language": "zh"}
		if guidance != "" {
			body["instructions"] = guidance
		}
		raw, _ := json.Marshal(body)
		response := send(handler, "POST", "/v1/translate", string(raw), token, "application/json")
		if response.Code != 200 {
			t.Fatalf("instructions request: %d %s", response.Code, response.Body)
		}
	}
	if len(received) != 3 || received[0] != "" || received[1] != "This is a formal article for alliance leadership." ||
		received[2] != strings.Repeat("中", 2000) {
		t.Fatalf("guidance not forwarded: %q", received)
	}
}

func TestAPIRejectsInvalidInstructionsBeforeTranslation(t *testing.T) {
	calls := 0
	provider := translatorFunc(func(context.Context, translation.Request, []glossary.Term) (translation.Result, error) {
		calls++
		return translation.Result{}, nil
	})
	handler, _, _ := setupConfigured(t, provider, func(cfg *config.Config) { cfg.Server.MaxBodyBytes = 65536 })
	for _, guidance := range []any{strings.Repeat("x", 2001), "bad\x00guidance", 42, []string{"formal"}} {
		raw, _ := json.Marshal(map[string]any{"text": "Raven", "target_language": "zh", "instructions": guidance})
		response := send(handler, "POST", "/v1/translate", string(raw), token, "application/json")
		if response.Code != 400 {
			t.Fatalf("invalid instructions accepted: %d %s", response.Code, response.Body)
		}
	}
	if calls != 0 {
		t.Fatal("invalid instructions incurred provider calls")
	}
}
