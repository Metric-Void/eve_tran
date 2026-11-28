package embedding_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/embedding"
	"eve-tran/internal/embeddingtest"
	"eve-tran/internal/glossary"
)

func TestBatchOrderingPreprocessingAndProfiles(t *testing.T) {
	f := embeddingtest.New()
	defer f.Close()
	cfg := f.Config()
	cfg.DocumentPrefix, cfg.QueryPrefix = "passage: ", "query: "
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	term := glossary.Term{ID: "not-for-embedding", Names: map[string]string{"zh": "乌鸦级", "en": "Raven"},
		Slang: "乌鸦", Context: "Caldari battleship"}
	text := client.DocumentText(term)
	if !strings.HasPrefix(text, "passage: en: Raven\nzh: 乌鸦级") || !strings.Contains(text, "Slang: 乌鸦") ||
		strings.Contains(text, term.ID) {
		t.Fatal("non-deterministic translation preprocessing")
	}
	vectors, err := client.Vectors(context.Background(), []string{text, "Jita"})
	if err != nil || !reflect.DeepEqual(vectors, [][]float32{{1, 0, 0}, {0, 1, 0}}) {
		t.Fatalf("batch response indices: %v %v", vectors, err)
	}
	if _, err := client.Query(context.Background(), "missile platform"); err != nil {
		t.Fatal(err)
	}
	if got := f.Inputs()[1][0]; got != "query: missile platform" {
		t.Fatalf("query prefix: %q", got)
	}
	same := cfg
	same.Timeout = time.Second
	copy, _ := embedding.New(same)
	if copy.Profile().ID != client.Profile().ID {
		t.Fatal("operational timeout invalidated reusable vectors")
	}
	for _, mutate := range []func(*config.Embedding){
		func(c *config.Embedding) { c.Model = "different" },
		func(c *config.Embedding) { c.Dimensions = 2 },
		func(c *config.Embedding) { c.Endpoint += "/other" },
		func(c *config.Embedding) { c.QueryPrefix = "different" },
		func(c *config.Embedding) { c.DocumentPrefix = "different" },
		func(c *config.Embedding) { c.MaxInputRunes++ },
	} {
		other := cfg
		mutate(&other)
		changed, err := embedding.New(other)
		if err != nil || changed.Profile().ID == client.Profile().ID {
			t.Fatal("vector-space change reused old profile")
		}
	}
}

func TestCompactDocumentAndQueryBatch(t *testing.T) {
	f := embeddingtest.New()
	defer f.Close()
	cfg := f.Config()
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	term := glossary.Term{Names: map[string]string{"en": "Pochven", "zh": "波赫文"}, Context: strings.Repeat("界", 500)}
	text := client.DocumentText(term)
	if strings.Count(text, "界") != 240 || !strings.Contains(text, "en: Pochven") {
		t.Fatal("long descriptions must not drown multilingual entity names")
	}
	vectors, err := client.Queries(context.Background(), []string{"full text", "Pochven"})
	if err != nil || len(vectors) != 2 {
		t.Fatalf("query anchors: %v %v", vectors, err)
	}
	if _, err := client.Queries(context.Background(), []string{"ok", " "}); err == nil {
		t.Fatal("empty anchor accepted")
	}
}

func TestRejectMalformedEmbeddingResponses(t *testing.T) {
	for _, raw := range []string{
		`{`, `{}`, `{"data":[]}`,
		`{"data":[{"embedding":[1,0,0]}]}`,
		`{"data":[{"index":1,"embedding":[1,0,0]}]}`,
		`{"data":[{"index":0,"embedding":[1,0]}]}`,
		`{"data":[{"index":0,"embedding":[0,0,0]}]}`,
		`{"data":[{"index":0,"embedding":[1e39,0,0]}]}`,
		`{"data":[{"index":0,"embedding":[1e-100,0,0]}]}`,
		`{"data":[{"index":0,"embedding":[1,0,0]},{"index":0,"embedding":[1,0,0]}]}`,
		strings.Repeat("x", (8<<20)+1),
	} {
		t.Run(raw[:min(len(raw), 55)], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(raw)) }))
			defer server.Close()
			cfg := config.Defaults().Embedding
			cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, server.URL, "test", 3
			client, err := embedding.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			texts := []string{"Raven"}
			if strings.Contains(raw, `},{"index":0`) {
				texts = append(texts, "Jita")
			}
			if _, err := client.EmbedStrings(context.Background(), texts); err == nil {
				t.Fatal("invalid vectors accepted")
			}
		})
	}
}

func TestDisabledTimeoutCancellationAndRedaction(t *testing.T) {
	cfg := config.Defaults().Embedding
	cfg.APIKeyEnv = "MISSING_DISABLED_EMBEDDING_KEY"
	client, err := embedding.New(cfg)
	if err != nil || client != nil {
		t.Fatal("disabled client resolved credentials")
	}
	f := embeddingtest.New()
	defer f.Close()
	_, release := f.Block()
	defer release()
	cfg = f.Config()
	cfg.Timeout = 10 * time.Millisecond
	client, err = embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Query(context.Background(), "private text"); err == nil || strings.Contains(err.Error(), f.Server.URL) {
		t.Fatal("timeout did not fail safely")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Query(ctx, "private text"); !errors.Is(err, context.Canceled) {
		t.Fatal("request cancellation lost")
	}
	if f.Calls.Load() != 1 {
		t.Fatal("unexpected retries")
	}
}

func TestDimensionsCredentialsAndNoRedirect(t *testing.T) {
	t.Setenv("FIXTURE_EMBEDDING_KEY", "not-a-real-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer not-a-real-key" {
			t.Error("missing independent embedding credential")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["dimensions"] != float64(3) || body["encoding_format"] != "float" {
			t.Error("embedding request shape")
		}
		http.Redirect(w, r, "/must-not-follow", 302)
	}))
	defer server.Close()
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions, cfg.SendDimensions, cfg.APIKeyEnv = true, server.URL, "test", 3, true, "FIXTURE_EMBEDDING_KEY"
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Query(context.Background(), "Raven"); err == nil || strings.Contains(err.Error(), "not-a-real-key") {
		t.Fatal("redirect followed or secret leaked")
	}
}

func TestCosineNormalizationAndInputBudgets(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[3e30,4e30,0]}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, server.URL, "test", 3
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := client.Vectors(context.Background(), []string{"Raven"})
	if err != nil || vectors[0][0] < 0.599 || vectors[0][0] > 0.601 || vectors[0][1] < 0.799 || vectors[0][1] > 0.801 {
		t.Fatalf("finite float32 cosine normalization: %v %v", vectors, err)
	}
	if _, err := client.Query(context.Background(), " "); err == nil {
		t.Fatal("empty query accepted")
	}
	if _, err := client.EmbedStrings(context.Background(), []string{strings.Repeat("x", cfg.MaxInputRunes+1)}); err == nil {
		t.Fatal("over-budget input accepted")
	}
	if calls != 1 {
		t.Fatal("invalid input made external requests")
	}
}

func TestDimensionMismatchDiagnostic(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	fixture := embeddingtest.New()
	defer fixture.Close()
	cfg := fixture.Config()
	cfg.Dimensions = 2
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Query(context.Background(), "Raven")
	if err == nil || err.Error() != "embedding endpoint returned 3 dimensions; configured 2" {
		t.Fatalf("expected safe dimension counts, got %v", err)
	}
	if !strings.Contains(logs.String(), `"level":"WARN"`) ||
		!strings.Contains(logs.String(), `"configured_dimensions":2`) ||
		!strings.Contains(logs.String(), `"returned_dimensions":3`) {
		t.Fatal("dimension mismatch did not emit an actionable warning")
	}
}

func TestLocalOllamaWithoutAPIKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "" {
			t.Error("local endpoint should work without an API key")
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0,0]}]}`))
	}))
	defer server.Close()
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, server.URL+"/v1/embeddings", "local-model", 3
	cfg.APIKeyEnv, cfg.APIKeyFile = "", ""
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Query(context.Background(), "private input"); err != nil {
		t.Fatal(err)
	}
}

func TestActionableSafeFailureLogs(t *testing.T) {
	for _, test := range []struct {
		status     int
		body, want string
	}{
		{404, `{"error":"model 'private-model' not found; private-input private-token"}`, "model not found"},
		{404, "private-input private-token", "endpoint not found"},
		{401, "private-input private-token", "authentication/access rejected"},
		{500, "private-input private-token", "embedding server error"},
		{400, `{"error":"input length exceeds context length private-input"}`, "input exceeds model context"},
		{200, `{"embeddings":[[1,0,0]]}`, "native embedding response"},
	} {
		t.Run(test.want, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(old)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			cfg := config.Defaults().Embedding
			cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, server.URL, "local", 3
			client, err := embedding.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Query(context.Background(), "private-input")
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(logs.String(), test.want) {
				t.Fatalf("missing actionable failure: %v", err)
			}
			for _, private := range []string{"private-model", "private-input", "private-token", server.URL} {
				if strings.Contains(logs.String(), private) || strings.Contains(err.Error(), private) {
					t.Fatal("diagnostics exposed private provider content")
				}
			}
		})
	}
}

func TestConnectionRefusedDiagnostic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	endpoint := server.URL
	server.Close()
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, endpoint, "local", 3
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Query(context.Background(), "private-input"); err == nil ||
		!strings.Contains(err.Error(), "connection refused") || strings.Contains(err.Error(), endpoint) {
		t.Fatalf("missing safe connection diagnosis: %v", err)
	}
}
