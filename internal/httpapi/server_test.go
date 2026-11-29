package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/api"
	"eve-tran/internal/config"
	"eve-tran/internal/embeddingtest"
	"eve-tran/internal/glossary"
	appruntime "eve-tran/internal/runtime"
	"eve-tran/internal/sdetest"
	"eve-tran/internal/translation"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"gopkg.in/yaml.v3"
)

type translatorFunc func(context.Context, translation.Request, []glossary.Term) (translation.Result, error)

func (f translatorFunc) Translate(ctx context.Context, r translation.Request, terms []glossary.Term) (translation.Result, error) {
	return f(ctx, r, terms)
}

const token = "client-api-key-longer-than-32-characters"

func setup(t *testing.T, provider translation.Translator) (http.Handler, *bytes.Buffer) {
	handler, logs, _ := setupConfigured(t, provider, nil)
	return handler, logs
}

func setupConfigured(t *testing.T, provider translation.Translator, configure func(*config.Config)) (http.Handler, *bytes.Buffer, *appruntime.Store) {
	t.Helper()
	dir := t.TempDir()
	words := filepath.Join(dir, "words.csv")
	if err := os.WriteFile(words, []byte("id,en\nshared,Raven\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Glossaries["shared"] = words
	cfg.Server.MaxBodyBytes = 1024
	digest := sha256.Sum256([]byte(token))
	cfg.APIKeys = []config.APIKey{{ID: "client", Scope: "shared", SHA256: hex.EncodeToString(digest[:])}}
	if configure != nil {
		configure(&cfg)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := appruntime.New(context.Background(), path,
		func(context.Context, config.LLM) (translation.Translator, error) { return provider, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	logs := &bytes.Buffer{}
	engine, err := New(store, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return engine, logs, store
}

func TestSDEBootstrapReadinessAndWarnings(t *testing.T) {
	t.Setenv("EVE_TRAN_DATABASE_URL", sdetest.DatabaseURL(t))
	fixture := sdetest.New("types")
	t.Cleanup(fixture.Close)
	// Hold the import until the initial readiness and warning assertions finish.
	gate := make(chan struct{})
	fixture.Change(func(state *sdetest.State) { state.Gates["/tranquility/latest/"] = gate })
	provider := translatorFunc(func(context.Context, translation.Request, []glossary.Term) (translation.Result, error) {
		return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
	})
	handler, _, store := setupConfigured(t, provider, func(cfg *config.Config) {
		cfg.SDE.Enabled, cfg.SDE.ManifestURL, cfg.SDE.Tables = true, fixture.URL(), []string{"types"}
	})
	before := send(handler, "GET", "/readyz", "", "", "")
	if before.Code != 503 || !strings.Contains(before.Body.String(), "sde_unavailable") {
		close(gate)
		t.Fatalf("initial bootstrap readiness: %d %s", before.Code, before.Body)
	}
	body := `{"text":"Raven","target_language":"zh"}`
	before = send(handler, "POST", "/v1/translate", body, token, "application/json")
	if before.Code != 200 || !strings.Contains(before.Body.String(), translation.SDEUnavailable) {
		close(gate)
		t.Fatal("bootstrap translation warning absent")
	}
	close(gate)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !store.Current().HasSDE() {
		select {
		case <-deadline.C:
			t.Fatal("SDE bootstrap timed out")
		case <-ticker.C:
		}
	}
	after := send(handler, "GET", "/readyz", "", "", "")
	if after.Code != 200 || !strings.Contains(after.Body.String(), "dictionary_sde") {
		t.Fatalf("readiness after bootstrap: %d %s", after.Code, after.Body)
	}
	after = send(handler, "POST", "/v1/translate", body, token, "application/json")
	var result api.TranslationResponse
	if err := json.Unmarshal(after.Body.Bytes(), &result); err != nil || after.Code != 200 ||
		result.Warnings == nil || len(result.Warnings) != 0 {
		t.Fatalf("incorrect post-bootstrap warning: %d %s", after.Code, after.Body)
	}
	validateResponse(t, httptest.NewRequest("POST", "/v1/translate", nil), after)
}

func TestEmbeddingBootstrapAndFailureAreExplicit(t *testing.T) {
	t.Setenv("EVE_TRAN_DATABASE_URL", sdetest.DatabaseURL(t))
	f := embeddingtest.New()
	t.Cleanup(f.Close)
	_, release := f.Block()
	t.Cleanup(release)
	calls := 0
	provider := translatorFunc(func(ctx context.Context, request translation.Request, _ []glossary.Term) (translation.Result, error) {
		calls++
		docs, err := request.Retriever.Search(ctx, "strike vessel", 10)
		if err != nil {
			return translation.Result{}, err
		}
		if len(docs) != 1 || docs[0].Names["en"] != "Raven" {
			t.Error("hybrid context absent")
		}
		return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
	})
	handler, logs, store := setupConfigured(t, provider, func(cfg *config.Config) {
		cfg.Embedding = f.Config()
		cfg.Retrieval.Mode = "hybrid" // This test deliberately requires embeddings.
	})
	result := send(handler, "GET", "/readyz", "", "", "")
	if result.Code != 503 || !strings.Contains(result.Body.String(), "embedding_unavailable") {
		t.Fatal("embedding bootstrap advertised ready")
	}
	body := `{"text":"strike vessel","target_language":"zh"}`
	result = send(handler, "POST", "/v1/translate", body, token, "application/json")
	if result.Code != 503 || calls != 0 {
		t.Fatal("initial indexing caused a model call or silent lexical fallback")
	}
	release()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !store.Current().HasEmbeddings() {
		select {
		case <-deadline.C:
			t.Fatal("embedding bootstrap timed out")
		case <-ticker.C:
		}
	}
	embeddingCalls := f.Calls.Load()
	result = send(handler, "GET", "/readyz", "", "", "")
	if result.Code != 200 || !strings.Contains(result.Body.String(), "hybrid_glossary_database") {
		t.Fatal("hybrid readiness mode absent")
	}
	if f.Calls.Load() != embeddingCalls {
		t.Fatal("readiness probe made an embedding request")
	}
	result = send(handler, "POST", "/v1/translate", body, token, "application/json")
	if result.Code != 200 || calls != 1 || !strings.Contains(result.Body.String(), translation.SDEUnavailable) {
		t.Fatalf("hybrid glossary response: %d %s", result.Code, result.Body)
	}
	f.FailAt.Store(f.Calls.Load() + 1)
	result = send(handler, "POST", "/v1/translate", body, token, "application/json")
	if result.Code != 502 || strings.Contains(result.Body.String()+logs.String(), "private fixture data") {
		t.Fatal("embedding failure was ignored or leaked provider content")
	}
}

func TestDictionaryDoesNotWaitForEmbeddingBootstrap(t *testing.T) {
	t.Setenv("EVE_TRAN_DATABASE_URL", sdetest.DatabaseURL(t))
	f := embeddingtest.New()
	t.Cleanup(f.Close)
	arrived, release := f.Block()
	t.Cleanup(release)
	provider := translatorFunc(func(ctx context.Context, request translation.Request, _ []glossary.Term) (translation.Result, error) {
		docs, err := request.Retriever.Search(ctx, "Raven", 10)
		if err != nil {
			return translation.Result{}, err
		}
		if len(docs) != 1 {
			t.Error("dictionary candidates unavailable while vector index is pending")
		}
		return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
	})
	handler, _, store := setupConfigured(t, provider, func(cfg *config.Config) { cfg.Embedding = f.Config() })
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("indexer did not start")
	}
	if store.Current().AwaitingEmbeddings() {
		t.Fatal("dictionary readiness incorrectly depends on embeddings")
	}
	result := send(handler, "GET", "/readyz", "", "", "")
	if result.Code != 200 {
		t.Fatalf("dictionary not ready: %d %s", result.Code, result.Body)
	}
	calls := f.Calls.Load()
	result = send(handler, "POST", "/v1/translate", `{"text":"Raven","target_language":"zh"}`, token, "application/json")
	if result.Code != 200 || f.Calls.Load() != calls {
		t.Fatalf("dictionary translation attempted query embedding: %d %s", result.Code, result.Body)
	}
	release()
}

func send(handler http.Handler, method, path, body, credential, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	req.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func TestTranslateAndContract(t *testing.T) {
	called := false
	handler, logs := setup(t, translatorFunc(func(ctx context.Context, req translation.Request, terms []glossary.Term) (translation.Result, error) {
		called = true
		terms, err := req.Retriever.Search(ctx, "Raven", 10)
		if err != nil || req.TargetLanguage != "zh" || len(terms) != 1 || terms[0].ID != "shared" {
			t.Errorf("incorrect scoped request: %#v %#v", req, terms)
		}
		return translation.Result{Text: "乌鸦级", Action: translation.Translated, DetectedLanguages: []string{"en"}}, nil
	}))
	body := `{"text":"private user input Raven","target_language":"cn"}`
	response := send(handler, "POST", "/v1/translate", body, token, "application/json")
	if response.Code != 200 || !called {
		t.Fatalf("response %d: %s", response.Code, response.Body)
	}
	var result api.TranslationResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.TargetLanguage != "zh" || result.RequestId == "" ||
		len(result.Warnings) != 1 || result.Warnings[0] != translation.SDEUnavailable {
		t.Fatalf("invalid result: %#v", result)
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "private user input") {
		t.Fatal("sensitive content was logged")
	}
	validateResponse(t, httptest.NewRequest("POST", "/v1/translate", strings.NewReader(body)), response)
}

func TestRequestRejections(t *testing.T) {
	calls := 0
	handler, _ := setup(t, translatorFunc(func(context.Context, translation.Request, []glossary.Term) (translation.Result, error) {
		calls++
		return translation.Result{}, errors.New("should not be invoked")
	}))
	for _, test := range []struct {
		name, body, key, content string
		status                   int
	}{
		{"missing auth", `{}`, "", "application/json", 401},
		{"wrong auth", `{}`, "invalid-key-16-characters", "application/json", 401},
		{"empty text", `{"text":"","target_language":"fr"}`, token, "application/json", 400},
		{"missing field", `{"text":"Raven"}`, token, "application/json", 400},
		{"unknown field", `{"text":"Raven","target_language":"fr","scope":"bob"}`, token, "application/json", 400},
		{"case collision", `{"text":"Raven","Text":"secret","target_language":"fr"}`, token, "application/json", 400},
		{"duplicate field", `{"text":"Raven","text":"secret","target_language":"fr"}`, token, "application/json", 400},
		{"invalid tag", `{"text":"Raven","target_language":"zh_CN"}`, token, "application/json", 400},
		{"malformed", `{`, token, "application/json", 400},
		{"trailing JSON", `{"text":"Raven","target_language":"fr"} {}`, token, "application/json", 400},
		{"oversize", `{"text":"` + strings.Repeat("x", 1100) + `","target_language":"fr"}`, token, "application/json", 413},
		{"wrong type", `{}`, token, "text/plain", 415},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := send(handler, "POST", "/v1/translate", test.body, test.key, test.content)
			if response.Code != test.status {
				t.Fatalf("got %d want %d: %s", response.Code, test.status, response.Body)
			}
			var output api.Error
			if err := json.Unmarshal(response.Body.Bytes(), &output); err != nil || output.RequestId == "" {
				t.Fatalf("invalid error envelope: %s", response.Body)
			}
			validateResponse(t, httptest.NewRequest("POST", "/v1/translate", nil), response)
		})
	}
	if calls != 0 {
		t.Fatalf("invalid requests invoked translator %d times", calls)
	}
}

func TestHealthReadinessAndDocs(t *testing.T) {
	handler, _ := setup(t, nil)
	for path, status := range map[string]int{"/healthz": 200, "/readyz": 503, "/docs": 200, "/openapi.yaml": 200} {
		result := send(handler, "GET", path, "", "", "")
		if result.Code != status {
			t.Errorf("%s: %d %s", path, result.Code, result.Body)
		}
	}
	result := send(handler, "POST", "/v1/translate", `{"text":"hello","target_language":"fr"}`, token, "application/json")
	if result.Code != 503 {
		t.Fatalf("disabled provider should return 503: %d", result.Code)
	}
}

func TestProviderErrorsAreRedacted(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
	}{
		{errors.New("provider echoed secret-not-for-clients"), 502},
		{context.DeadlineExceeded, 504},
	} {
		handler, logs := setup(t, translatorFunc(func(context.Context, translation.Request, []glossary.Term) (translation.Result, error) {
			return translation.Result{}, test.err
		}))
		result := send(handler, "POST", "/v1/translate", `{"text":"hello","target_language":"fr"}`, token, "application/json")
		if result.Code != test.status || strings.Contains(result.Body.String()+logs.String(), "secret-not-for-clients") {
			t.Fatalf("provider error leaked or wrong status: %d %s", result.Code, result.Body)
		}
	}
}

func TestCancellationReachesProvider(t *testing.T) {
	handler, _ := setup(t, translatorFunc(func(ctx context.Context, _ translation.Request, _ []glossary.Term) (translation.Result, error) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Error("request cancellation was lost through Gin")
		}
		return translation.Result{}, ctx.Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("POST", "/v1/translate", strings.NewReader(`{"text":"hello","target_language":"fr"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), req)
}

func validateResponse(t *testing.T, request *http.Request, response *httptest.ResponseRecorder) {
	t.Helper()
	spec, err := api.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		t.Fatal(err)
	}
	route, params, err := router.FindRoute(request)
	if err != nil {
		t.Fatal(err)
	}
	err = openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: request, Route: route, PathParams: params,
		},
		Status: response.Code, Header: response.Header(),
		Body: io.NopCloser(bytes.NewReader(response.Body.Bytes())),
	})
	if err != nil {
		t.Fatalf("response violates OpenAPI: %v", err)
	}
}
