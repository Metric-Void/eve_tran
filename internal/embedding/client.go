// Package embedding supplies a bounded Eino Embedder for OpenAI-compatible APIs.
package embedding

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/glossary"

	eino "github.com/cloudwego/eino/components/embedding"
)

type Profile struct {
	ID, Model, Preprocessing string
	Dimensions               int
}

type Client struct {
	cfg     config.Embedding
	http    *http.Client
	key     string
	profile Profile
}

var _ eino.Embedder = (*Client)(nil)

func New(cfg config.Embedding) (*Client, error) {
	return NewWithTransport(cfg, nil)
}

// NewWithTransport supports bounded diagnostics without changing global HTTP state.
func NewWithTransport(cfg config.Embedding, transport http.RoundTripper) (*Client, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	key, err := config.Secret(cfg.APIKeyEnv, cfg.APIKeyFile, false)
	if err != nil {
		return nil, err
	}
	// Include all vector-space/preprocessing choices, not operational budgets or
	// secrets. To invalidate a model changed in-place, change its model identifier.
	data, _ := json.Marshal([]any{cfg.Endpoint, cfg.Model, cfg.Dimensions, cfg.SendDimensions,
		cfg.Preprocessing, cfg.MaxInputRunes, cfg.DocumentPrefix, cfg.QueryPrefix})
	hash := sha256.Sum256(data)
	return &Client{
		cfg: cfg, key: key,
		profile: Profile{hex.EncodeToString(hash[:]), cfg.Model, cfg.Preprocessing, cfg.Dimensions},
		http: &http.Client{Timeout: cfg.Timeout, Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (c *Client) Profile() Profile                 { return c.profile }
func (c *Client) BatchSize() int                   { return c.cfg.BatchSize }
func (c *Client) TraceSecrets(ctx context.Context) { debugtrace.Secrets(ctx, c.key) }

func (c *Client) text(prefix, value string) string {
	runes := []rune(prefix + value)
	return string(runes[:min(len(runes), c.cfg.MaxInputRunes)])
}

// DocumentText deliberately excludes game/concept IDs. Language labels, sparse
// names, slang, and sense context are deterministic across map iteration orders.
func (c *Client) DocumentText(term glossary.Term) string {
	languages := make([]string, 0, len(term.Names))
	for lang := range term.Names {
		languages = append(languages, lang)
	}
	sort.Strings(languages)
	var parts []string
	for _, lang := range languages {
		parts = append(parts, lang+": "+term.Names[lang])
	}
	if term.Slang != "" {
		parts = append(parts, "Slang: "+term.Slang)
	}
	// Long lore/item descriptions drown short multilingual entity names. Retain
	// structural context and a bounded description prefix for paraphrase recall.
	contextRunes := []rune(term.Context)
	const maxContextRunes = 240
	if c.cfg.Preprocessing == "translation-v2-compact" && len(contextRunes) > maxContextRunes {
		term.Context = string(contextRunes[:maxContextRunes])
	}
	parts = append(parts, "Context: "+term.Context)
	return c.text(c.cfg.DocumentPrefix, strings.Join(parts, "\n"))
}

func (c *Client) Query(ctx context.Context, query string) ([]float32, error) {
	vectors, err := c.Queries(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

// Queries embeds the original text and dictionary-derived anchors in one request.
func (c *Client) Queries(ctx context.Context, queries []string) ([][]float32, error) {
	if len(queries) == 0 || len(queries) > 8 || len(queries) > c.cfg.BatchSize {
		return nil, errors.New("embedding query batch exceeds configured budget")
	}
	texts := make([]string, len(queries))
	for i, query := range queries {
		if strings.TrimSpace(query) == "" {
			return nil, errors.New("embedding query must not be empty")
		}
		texts[i] = c.text(c.cfg.QueryPrefix, query)
	}
	return c.Vectors(ctx, texts)
}

func (c *Client) Vectors(ctx context.Context, texts []string) ([][]float32, error) {
	vectors, err := c.EmbedStrings(ctx, texts)
	if err != nil {
		return nil, err
	}
	out := make([][]float32, len(vectors))
	for i, vector := range vectors {
		out[i] = make([]float32, len(vector))
		var squaredNorm float64
		for _, v := range vector {
			f := float64(float32(v))
			squaredNorm += f * f
		}
		norm := math.Sqrt(squaredNorm)
		for j, v := range vector {
			// Cosine is scale-invariant. Unit normalization avoids float32
			// overflow/underflow inside PostgreSQL distance calculations.
			out[i][j] = float32(float64(float32(v)) / norm)
		}
	}
	return out, nil
}

// EmbedStrings makes exactly one request, with no retries or provider fallback.
// Per-call Eino overrides are rejected so index/query spaces cannot diverge.
func (c *Client) EmbedStrings(ctx context.Context, texts []string, opts ...eino.Option) (vectors [][]float64, err error) {
	debugtrace.Secrets(ctx, c.key)
	start := time.Now()
	defer func() {
		event := map[string]any{"model": c.cfg.Model, "dimensions": c.cfg.Dimensions, "count": len(texts), "duration_ms": time.Since(start).Milliseconds(), "failed": err != nil}
		if err != nil {
			event["error"] = err.Error()
			slog.WarnContext(ctx, "embedding request failed", "error", err.Error(),
				"inputs", len(texts), "duration_ms", time.Since(start).Milliseconds())
		}
		debugtrace.Add(ctx, "embedding.result", event)
	}()
	if len(opts) != 0 || len(texts) > c.cfg.BatchSize {
		return nil, errors.New("embedding call exceeds configured batch or option budget")
	}
	if len(texts) == 0 {
		return [][]float64{}, nil
	}
	for _, text := range texts {
		if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) ||
			utf8.RuneCountInString(text) > c.cfg.MaxInputRunes {
			return nil, errors.New("embedding text exceeds input budget or is invalid")
		}
	}
	var dimensions *int
	if c.cfg.SendDimensions {
		dimensions = &c.cfg.Dimensions
	}
	body, err := json.Marshal(struct {
		Model      string   `json:"model"`
		Input      []string `json:"input"`
		Encoding   string   `json:"encoding_format"`
		Dimensions *int     `json:"dimensions,omitempty"`
	}{c.cfg.Model, texts, "float", dimensions})
	if err != nil {
		return nil, errors.New("could not encode embedding input")
	}
	debugtrace.Add(ctx, "embedding.request", map[string]any{"model": c.cfg.Model, "dimensions": c.cfg.Dimensions, "inputs": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("could not construct embedding request")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transportError(err)
	}
	defer response.Body.Close()
	debugtrace.Add(ctx, "embedding.http", map[string]any{"status": response.StatusCode})
	if response.StatusCode != http.StatusOK {
		return nil, endpointError(response)
	}
	const maxResponse = 8 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return nil, errors.New("embedding response exceeds budget or could not be read")
	}
	var output struct {
		Data []struct {
			Index  *int      `json:"index"`
			Vector []float64 `json:"embedding"`
		} `json:"data"`
	}
	// Usage may include nested provider-specific cost details. Decode it
	// separately so optional diagnostics cannot invalidate a valid vector batch.
	var usage struct {
		Usage map[string]any `json:"usage"`
	}
	if json.Unmarshal(data, &usage) == nil && debugtrace.Enabled(ctx) {
		numbers := map[string]float64{}
		for key, value := range usage.Usage {
			if number, ok := value.(float64); ok {
				numbers[key] = number
			}
		}
		debugtrace.Add(ctx, "embedding.usage", numbers)
	}
	if err := json.Unmarshal(data, &output); err != nil {
		return nil, errors.New("embedding endpoint returned invalid JSON; check the OpenAI-compatible /v1/embeddings endpoint")
	}
	if len(output.Data) != len(texts) {
		var native struct {
			Embeddings json.RawMessage `json:"embeddings"`
			Embedding  json.RawMessage `json:"embedding"`
		}
		_ = json.Unmarshal(data, &native)
		if len(native.Embeddings) != 0 || len(native.Embedding) != 0 {
			return nil, errors.New("embedding endpoint returned a native embedding response; use Ollama's OpenAI-compatible /v1/embeddings endpoint, not /api/embed or /api/embeddings")
		}
		return nil, errors.New("embedding endpoint returned an invalid vector count")
	}
	out := make([][]float64, len(texts))
	for _, item := range output.Data {
		if item.Index == nil || *item.Index < 0 || *item.Index >= len(texts) || out[*item.Index] != nil {
			return nil, errors.New("embedding endpoint returned invalid indices")
		}
		if len(item.Vector) != c.cfg.Dimensions {
			slog.Warn("embedding dimension mismatch; refusing incompatible vectors",
				"configured_dimensions", c.cfg.Dimensions, "returned_dimensions", len(item.Vector))
			return nil, fmt.Errorf("embedding endpoint returned %d dimensions; configured %d", len(item.Vector), c.cfg.Dimensions)
		}
		var norm float64
		for _, v := range item.Vector {
			f := float32(v)
			if math.IsNaN(v) || math.IsInf(v, 0) || math.IsInf(float64(f), 0) {
				return nil, errors.New("embedding endpoint returned a non-finite vector")
			}
			norm += float64(f) * float64(f)
		}
		if norm == 0 {
			return nil, errors.New("embedding endpoint returned a zero vector")
		}
		out[*item.Index] = item.Vector
	}
	return out, nil
}
