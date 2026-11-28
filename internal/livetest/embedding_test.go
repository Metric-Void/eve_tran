package livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/embedding"
	"eve-tran/internal/glossary"

	"gopkg.in/yaml.v3"
)

// This smoke never starts a runtime, synchronizer, indexer, or chat model. It
// sends one batch of six short public synthetic inputs, with a hard HTTP budget.
func TestConfiguredEmbedding(t *testing.T) {
	path := os.Getenv("EVE_TRAN_LIVE_EMBEDDING_CONFIG")
	if path == "" {
		t.Skip("set EVE_TRAN_LIVE_EMBEDDING_CONFIG explicitly for one bounded embedding request")
	}
	if err := config.LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("could not open live embedding configuration")
	}
	defer file.Close()
	cfg := config.Defaults()
	decoder := yaml.NewDecoder(io.LimitReader(file, 1<<20))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal("live configuration is not valid YAML")
	}
	if !cfg.Embedding.Enabled || cfg.Embedding.BatchSize < 6 {
		t.Fatal("embedding smoke requires embeddings enabled and batch_size >= 6")
	}
	if cfg.Embedding.APIKeyFile != "" && !filepath.IsAbs(cfg.Embedding.APIKeyFile) {
		cfg.Embedding.APIKeyFile = filepath.Join(filepath.Dir(path), cfg.Embedding.APIKeyFile)
	}
	budget := &embeddingBudget{}
	client, err := embedding.NewWithTransport(cfg.Embedding, budget)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		t.Logf("requests=%d inputs=6 configured_dimensions=%d prompt_tokens=%d reported_cost_usd=%.8f cost_present=%t",
			budget.requests, cfg.Embedding.Dimensions, budget.tokens, budget.cost, budget.hasCost)
	}()
	docs := []glossary.Term{
		{ID: "raven", Names: map[string]string{"en": "Raven", "zh": "乌鸦级"}, Context: "EVE Online Caldari battleship using cruise missiles and torpedoes. A spacecraft, not a bird."},
		{ID: "jita", Names: map[string]string{"en": "Jita", "zh": "吉他"}, Context: "EVE Online solar system and major trade hub. A star system, not a musical instrument."},
		{ID: "guitar", Names: map[string]string{"en": "guitar", "zh": "吉他"}, Context: "A six-string musical instrument used to play songs. Not an EVE Online star system."},
	}
	queries := []string{"乌鸦级导弹战列舰", "EVE Online interstellar trading hub", "弹奏音乐的六弦乐器"}
	inputs := make([]string, 0, 6)
	for _, doc := range docs {
		inputs = append(inputs, client.DocumentText(doc))
	}
	for _, query := range queries {
		runes := []rune(cfg.Embedding.QueryPrefix + query)
		inputs = append(inputs, string(runes[:min(len(runes), cfg.Embedding.MaxInputRunes)]))
	}
	// Keep this smoke independent of potentially large user-selected budgets.
	for _, input := range inputs {
		if len([]rune(input)) > 1024 {
			t.Fatal("live smoke input exceeds its fixed budget")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	vectors, err := client.Vectors(ctx, inputs)
	if err != nil {
		t.Fatalf("live embedding request failed: %v (HTTP requests=%d, status=%d)", err, budget.requests, budget.status)
	}
	for i, vector := range vectors {
		var norm float64
		for _, value := range vector {
			norm += float64(value) * float64(value)
		}
		if math.Abs(norm-1) > 0.001 {
			t.Fatalf("vector %d was not unit-normalized", i)
		}
	}
	for i := range queries {
		best, first, second := -1, -2.0, -2.0
		for j := range docs {
			score := 0.0
			for k, value := range vectors[len(docs)+i] {
				score += float64(value) * float64(vectors[j][k])
			}
			if score > first {
				best, second, first = j, first, score
			} else if score > second {
				second = score
			}
		}
		t.Logf("case=%d top_candidate=%s cosine=%.4f margin=%.4f", i+1, docs[best].ID, first, first-second)
		if best != i {
			t.Errorf("case %d: semantic top candidate did not match expected public fixture", i+1)
		}
	}
}

type embeddingBudget struct {
	requests, status, tokens int
	cost                     float64
	hasCost                  bool
}

func (b *embeddingBudget) RoundTrip(request *http.Request) (*http.Response, error) {
	b.requests++
	if b.requests > 1 {
		return nil, os.ErrPermission
	}
	response, err := http.DefaultTransport.RoundTrip(request)
	if response == nil {
		return response, err
	}
	b.status = response.StatusCode
	// Diagnostic output contains only usage, never inputs, keys, or vectors.
	if response.StatusCode == http.StatusOK {
		data, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		_ = response.Body.Close()
		if readErr != nil || len(data) > 1<<20 {
			return nil, io.ErrUnexpectedEOF
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
		var metadata struct {
			Usage struct {
				Tokens int      `json:"prompt_tokens"`
				Cost   *float64 `json:"cost"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &metadata) == nil {
			b.tokens = metadata.Usage.Tokens
			if metadata.Usage.Cost != nil {
				b.cost, b.hasCost = *metadata.Usage.Cost, true
			}
		}
	}
	return response, err
}
