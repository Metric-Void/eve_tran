package postgres

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"eve-tran/internal/config"
	"eve-tran/internal/embedding"
	"eve-tran/internal/embeddingtest"

	pgvector "github.com/pgvector/pgvector-go"
)

func TestNative4096DimensionIndexAndCosineSearch(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	terms, _ := fixtures(t)
	if err := store.Import(ctx, terms, nil); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input      []string `json:"input"`
			Dimensions *int     `json:"dimensions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if body.Dimensions != nil {
			t.Error("native dimensions should not send a dimensions parameter")
		}
		data := []map[string]any{}
		for i, input := range body.Input {
			vector := make([]float32, 4096)
			copy(vector, embeddingtest.Vector(input))
			data = append(data, map[string]any{"index": i, "embedding": vector})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	cfg := config.Defaults().Embedding
	cfg.Enabled, cfg.Endpoint, cfg.Model, cfg.Dimensions = true, server.URL, "native-4096-fixture", 4096
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100)
	if err != nil || !index.Complete {
		t.Fatalf("native 4096 index: %#v %v", index, err)
	}
	vector, err := client.Query(ctx, "trade hub")
	if err != nil {
		t.Fatal(err)
	}
	docs, err := store.HybridSearch(ctx, index.ID, "shared", "trade hub", vector, 2)
	if err != nil || len(docs) != 2 || docs[0].ID != "jita" {
		t.Fatalf("4096-dimensional cosine query: %#v %v", docs, err)
	}
	// The old pgvector foundation also upgrades safely without losing its
	// dimension-equality and nonzero-norm constraints.
	if err := store.PutEmbedding(ctx, terms.Revision, "shared", "jita", "native-4096-fixture", vector); err != nil {
		t.Fatal(err)
	}
	zero := make([]float32, 4096)
	if _, err := store.pool.Exec(ctx, `UPDATE embedding_cache SET embedding=$1`, pgvector.NewVector(zero)); err == nil {
		t.Fatal("dimension migration removed the nonzero-vector constraint")
	}
}
