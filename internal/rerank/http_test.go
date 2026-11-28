package rerank

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/glossary"
)

func TestDisabled(t *testing.T) {
	client, err := New(config.Defaults().Rerank)
	if err != nil || client != nil {
		t.Fatal("disabled reranking must not create a client")
	}
}

func TestMeanScoreCutoffBeforeTopN(t *testing.T) {
	for _, test := range []struct {
		name   string
		scores []float64
		limit  int
		want   []string
	}{
		{"below mean removed", []float64{0.1, 0.9, 0.2}, 3, []string{"b"}},
		{"equal to mean retained", []float64{0, 0.5, 1}, 3, []string{"c", "b"}},
		{"equal scores retained", []float64{0.7, 0.7, 0.7}, 3, []string{"a", "b", "c"}},
		{"top n after full candidate average", []float64{0.9, 0.8, 0.7, 0}, 2, []string{"a", "b"}},
		{"negative scores", []float64{-3, -2, -1}, 3, []string{"c", "b"}},
		{"single candidate", []float64{0.001}, 1, []string{"a"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					TopN int `json:"top_n"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if request.TopN != len(test.scores) {
					t.Error("mean must be computed over all supplied candidates")
				}
				results := []map[string]any{}
				for i, score := range test.scores {
					results = append(results, map[string]any{"index": i, "relevance_score": score})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
			}))
			defer server.Close()
			cfg := config.Defaults().Rerank
			cfg.Enabled, cfg.Endpoint, cfg.Model = true, server.URL, "test"
			cfg.TopN = test.limit
			client, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			docs := []glossary.Term{}
			for i := range test.scores {
				docs = append(docs, glossary.Term{ID: string(rune('a' + i))})
			}
			result, err := client.Rerank(context.Background(), "query", docs, test.limit)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, doc := range result {
				ids = append(ids, doc.ID)
			}
			if !reflect.DeepEqual(ids, test.want) {
				t.Fatalf("got %v want %v", ids, test.want)
			}
		})
	}
}

func TestReorderAndValidate(t *testing.T) {
	for _, test := range []struct {
		name, response string
		valid          bool
	}{
		{"ordered", `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`, true},
		{"duplicate", `{"results":[{"index":1,"relevance_score":0.9},{"index":1,"relevance_score":0.1}]}`, false},
		{"out of bounds", `{"results":[{"index":5,"relevance_score":0.9}]}`, false},
		{"missing index", `{"results":[{"relevance_score":0.9}]}`, false},
		{"missing score", `{"results":[{"index":0}]}`, false},
		{"incomplete scores", `{"results":[{"index":0,"relevance_score":0.9}]}`, false},
		{"empty", `{"results":[]}`, false},
		{"invalid JSON", `not JSON`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Documents []string `json:"documents"`
					TopN      int      `json:"top_n"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				if request.TopN != 2 || len(request.Documents) != 2 {
					t.Error("candidate or top_n budget was not preserved")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.response))
			}))
			defer server.Close()
			cfg := config.Defaults().Rerank
			cfg.Enabled, cfg.Endpoint, cfg.Model = true, server.URL, "test"
			client, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			terms, err := client.Rerank(context.Background(), "Raven", []glossary.Term{{ID: "bird"}, {ID: "ship"}}, 2)
			if test.valid {
				if err != nil || len(terms) != 1 || terms[0].ID != "ship" {
					t.Fatalf("reorder failed: %#v %v", terms, err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid rerank output")
			}
		})
	}
}

func TestTimeoutAndStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(100 * time.Millisecond):
		}
	}))
	defer server.Close()
	cfg := config.Defaults().Rerank
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Timeout = true, server.URL, "test", 10*time.Millisecond
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Rerank(context.Background(), "Raven", []glossary.Term{{ID: "ship"}}, 1); err == nil {
		t.Fatal("timeout should fail explicitly")
	}
}
