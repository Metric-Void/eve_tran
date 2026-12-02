// Package rerank implements a bounded, optional Cohere-compatible rerank client.
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"time"
	"unicode/utf8"

	"eve-tran/internal/config"
	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"
	"eve-tran/internal/glossary"
)

type Client struct {
	settings config.Rerank
	client   *http.Client
	key      string
}

func (c *Client) TraceSecrets(ctx context.Context) {
	debugtrace.Secrets(ctx, c.key)
	failurelog.Secrets(ctx, c.key)
}

func New(cfg config.Rerank) (*Client, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	key, err := config.Secret(cfg.APIKeyEnv, cfg.APIKeyFile, false)
	if err != nil {
		return nil, fmt.Errorf("rerank credential: %w", err)
	}
	return &Client{
		settings: cfg, key: key,
		client: &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *Client) Rerank(ctx context.Context, query string, docs []glossary.Term, topN int) ([]glossary.Term, error) {
	c.TraceSecrets(ctx)
	start := time.Now()
	if len(docs) == 0 || topN <= 0 {
		return []glossary.Term{}, nil
	}
	// Mention-group limits are configured by the dictionary caller. This bound
	// is a transport safety ceiling, not a second global retrieval budget.
	if len(docs) > 128 || len(query) > 65536 {
		return nil, errors.New("rerank input exceeds transport budget")
	}
	topN = min(topN, len(docs))
	documents := make([]string, len(docs))
	for i, doc := range docs {
		data, err := json.Marshal(doc)
		if err != nil {
			return nil, errors.New("could not encode rerank document")
		}
		if len(data) > 8192 {
			data = data[:8192]
			for !utf8.Valid(data) {
				data = data[:len(data)-1]
			}
		}
		documents[i] = string(data)
	}
	payload, err := json.Marshal(struct {
		Model     string   `json:"model"`
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		TopN      int      `json:"top_n"`
	}{c.settings.Model, query, documents, len(docs)})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.settings.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("could not construct rerank request")
	}
	request.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		request.Header.Set("Authorization", "Bearer "+c.key)
	}
	failurelog.BeginHTTP(ctx, "rerank")
	response, err := c.client.Do(request)
	if err != nil {
		failurelog.NetworkError(ctx, "rerank", err)
		// The HTTP client's error may include endpoint details; expose only a class.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("rerank request failed or timed out")
	}
	failurelog.ObserveResponse(ctx, "rerank", response)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		failurelog.ReadErrorResponse(ctx, response)
		return nil, errors.New("rerank endpoint rejected the request")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("rerank response exceeds budget or could not be read")
	}
	var output struct {
		Results []struct {
			Index *int     `json:"index"`
			Score *float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &output); err != nil || len(output.Results) != len(docs) {
		if failurelog.WantsModelOutput(ctx) {
			failurelog.Set(ctx, "rerank_response", string(data))
		}
		return nil, errors.New("rerank endpoint returned invalid results")
	}
	seen := map[int]bool{}
	ordered := make([]glossary.Term, 0, len(output.Results))
	mean, compensation := 0.0, 0.0
	minScore, maxScore := math.Inf(1), math.Inf(-1)
	for _, result := range output.Results {
		if result.Index == nil || result.Score == nil || *result.Index < 0 || *result.Index >= len(docs) ||
			seen[*result.Index] || math.IsInf(*result.Score, 0) || math.IsNaN(*result.Score) {
			if failurelog.WantsModelOutput(ctx) {
				failurelog.Set(ctx, "rerank_response", string(data))
			}
			return nil, errors.New("rerank endpoint returned invalid indices or scores")
		}
		seen[*result.Index] = true
		// Divide before summing to avoid overflowing on finite large scores.
		value := *result.Score/float64(len(output.Results)) - compensation
		next := mean + value
		compensation = (next - mean) - value
		mean = next
		minScore = min(minScore, *result.Score)
		maxScore = max(maxScore, *result.Score)
	}
	// Rounding must not put the mean outside the range (notably equal scores).
	mean = max(minScore, min(maxScore, mean))
	sort.SliceStable(output.Results, func(i, j int) bool {
		return *output.Results[i].Score > *output.Results[j].Score
	})
	belowMean := 0
	for _, result := range output.Results {
		if *result.Score < mean {
			belowMean++
			continue
		}
		if len(ordered) < topN {
			ordered = append(ordered, docs[*result.Index])
		}
	}
	debugtrace.Add(ctx, "rerank.scores", map[string]any{"model": c.settings.Model, "scores": output.Results,
		"mean_score": mean, "dropped_below_mean": belowMean, "documents": ordered, "duration_ms": time.Since(start).Milliseconds()})
	return ordered, nil
}
