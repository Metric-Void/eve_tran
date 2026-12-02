package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
	"eve-tran/internal/translation"
)

func TestHTTPKeyUsesOnlyExplicitGlossariesIncludingPublicOnly(t *testing.T) {
	for _, publicOnly := range []bool{false, true} {
		name := "multiple"
		if publicOnly {
			name = "public_only"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			provider := translatorFunc(func(ctx context.Context, req translation.Request, _ []glossary.Term) (translation.Result, error) {
				calls++
				docs, err := req.Retriever.Search(ctx, "Raven", 20)
				if err != nil {
					return translation.Result{}, err
				}
				want := 2
				if publicOnly {
					want = 0
				}
				if len(docs) != want {
					t.Errorf("authorized candidates=%v want count=%d", docs, want)
				}
				for _, doc := range docs {
					if doc.Glossary != "a" && doc.Glossary != "b" {
						t.Errorf("unassigned glossary leaked: %s", doc.Glossary)
					}
				}
				return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
			})
			handler, _, _ := setupConfigured(t, provider, func(cfg *config.Config) {
				dir := t.TempDir()
				for _, scope := range []string{"a", "b", "private"} {
					path := filepath.Join(dir, scope+".csv")
					if err := os.WriteFile(path, []byte("id,en,zh\nsame,Raven,乌鸦级\n"), 0600); err != nil {
						t.Fatal(err)
					}
					cfg.Glossaries[scope] = path
				}
				cfg.APIKeys[0].Scopes = []string{"a", "b"}
				if publicOnly {
					cfg.APIKeys[0].Scopes = []string{}
				}
			})
			response := send(handler, "POST", "/v1/translate", `{"text":"Raven","target_language":"zh"}`, token, "application/json")
			if response.Code != http.StatusOK || calls != 1 {
				t.Fatalf("authorized request failed: %d %s", response.Code, response.Body.String())
			}
			response = send(handler, "POST", "/v1/translate", `{"text":"Raven","target_language":"zh","scopes":["private"]}`, token, "application/json")
			if response.Code < 400 || calls != 1 {
				t.Fatalf("request body changed authorized scopes: %d calls=%d", response.Code, calls)
			}
		})
	}
}
