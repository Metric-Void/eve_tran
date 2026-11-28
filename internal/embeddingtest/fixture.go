// Package embeddingtest provides a deterministic HTTP embedding fixture.
package embeddingtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"

	"eve-tran/internal/config"
)

type Fixture struct {
	Server  *httptest.Server
	Calls   atomic.Int32
	FailAt  atomic.Int32
	mu      sync.Mutex
	inputs  [][]string
	gate    <-chan struct{}
	arrived chan<- struct{}
}

func New() *Fixture {
	f := &Fixture{}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *Fixture) Close() { f.Server.Close() }
func (f *Fixture) Config() config.Embedding {
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, f.Server.URL+"/embeddings", "fixture-embedding", 3
	cfg.BatchSize, cfg.MaxBatches = 2, 100
	return cfg
}

func (f *Fixture) Block() (<-chan struct{}, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gate, arrived := make(chan struct{}), make(chan struct{}, 1)
	f.gate, f.arrived = gate, arrived
	var once sync.Once
	return arrived, func() { once.Do(func() { close(gate) }) }
}

func (f *Fixture) Inputs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.inputs))
	for i, input := range f.inputs {
		out[i] = append([]string{}, input...)
	}
	return out
}

func Vector(text string) []float32 {
	text = strings.ToLower(text)
	switch {
	case strings.Contains(text, "raven") || strings.Contains(text, "missile") || strings.Contains(text, "乌鸦") || strings.Contains(text, "strike vessel"):
		return []float32{1, 0, 0}
	case strings.Contains(text, "jita") || strings.Contains(text, "trade hub") || strings.Contains(text, "吉他"):
		return []float32{0, 1, 0}
	default:
		return []float32{0, 0, 1}
	}
}

func (f *Fixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/embeddings" {
		http.NotFound(w, r)
		return
	}
	var input struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Model != "fixture-embedding" {
		http.Error(w, "invalid embedding request", 400)
		return
	}
	call := f.Calls.Add(1)
	f.mu.Lock()
	f.inputs = append(f.inputs, append([]string{}, input.Input...))
	gate, arrived := f.gate, f.arrived
	f.mu.Unlock()
	if arrived != nil {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	if call == f.FailAt.Load() {
		http.Error(w, "provider echoed private fixture data", 503)
		return
	}
	// Reverse the response order: clients must honor explicit indices.
	data := []map[string]any{}
	for i := len(input.Input) - 1; i >= 0; i-- {
		data = append(data, map[string]any{"index": i, "embedding": Vector(input.Input[i])})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}
