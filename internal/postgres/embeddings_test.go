package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/debugtrace"
	"eve-tran/internal/embedding"
	"eve-tran/internal/embeddingtest"
	"eve-tran/internal/glossary"
	"eve-tran/internal/sdetest"
)

func TestEmbeddingProgressLogs(t *testing.T) {
	store := testStore(t)
	terms, _ := fixtures(t)
	ctx := context.Background()
	if err := store.Import(ctx, terms, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	f := embeddingtest.New()
	defer f.Close()
	cfg := f.Config()
	cfg.BatchSize = 1
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	f.FailAt.Store(2)
	if _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100); err == nil {
		t.Fatal("expected fixture failure")
	}
	f.FailAt.Store(0)
	if _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100); err != nil {
		t.Fatal(err)
	}
	before := logs.Len()
	if _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100); err != nil || logs.Len() != before {
		t.Fatal("complete cached index must not repeatedly log indexing work")
	}
	seen := map[string]bool{}
	decoder := json.NewDecoder(&logs)
	for decoder.More() {
		var event struct {
			Message                                    string `json:"msg"`
			Total, Done, Processing, Remaining, Cached int
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Total != event.Done+event.Processing+event.Remaining ||
			event.Done < 0 || event.Processing < 0 || event.Remaining < 0 {
			t.Fatalf("inconsistent indexing counts: %+v", event)
		}
		seen[event.Message] = true
		if event.Message == "embedding indexing complete" && (event.Done != event.Total || event.Processing != 0 || event.Remaining != 0 || event.Cached == 0) {
			t.Fatalf("completion/resume counts wrong: %+v", event)
		}
	}
	for _, message := range []string{"embedding indexing started", "embedding batch processing",
		"embedding batch committed", "embedding indexing interrupted; uncommitted inputs remain pending",
		"embedding indexing paused at batch budget; will resume", "embedding indexing complete"} {
		if !seen[message] {
			t.Errorf("missing progress log: %s", message)
		}
	}
}

func TestEmbeddingResumeReuseAndImmutableMembership(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	terms, paths := fixtures(t)
	if err := store.Import(ctx, terms, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	f := embeddingtest.New()
	defer f.Close()
	cfg := f.Config()
	cfg.BatchSize = 1
	client, err := embedding.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.FailAt.Store(2)
	partial, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100)
	if err == nil || partial.Batches != 1 || partial.Complete || f.Calls.Load() != 2 {
		t.Fatalf("batch failure/resume: %#v %v", partial, err)
	}
	if _, err := store.HybridSearch(ctx, partial.ID, "shared", "trade hub", []float32{0, 1, 0}, 10); err == nil {
		t.Fatal("partially indexed documents were exposed")
	}
	f.FailAt.Store(0)
	bounded, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 1)
	if err != nil || !bounded.Pending || bounded.Embedded != 1 {
		t.Fatalf("per-pass batch bound: %#v %v", bounded, err)
	}
	complete, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100)
	if err != nil || !complete.Complete || f.Calls.Load() != 8 {
		t.Fatalf("resume re-embedded committed batches: %#v %v calls=%d", complete, err, f.Calls.Load())
	}
	if _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100); err != nil || f.Calls.Load() != 8 {
		t.Fatal("complete index made unnecessary provider calls")
	}
	docs, err := store.HybridSearch(ctx, complete.ID, "shared", "trade hub", []float32{0, 1, 0}, 2)
	if err != nil || len(docs) != 2 || docs[0].ID != "jita" {
		t.Fatalf("semantic query was not used: %#v %v", docs, err)
	}
	docs, err = store.HybridSearch(ctx, complete.ID, "shared", "Raven", []float32{0, 1, 0}, 2)
	if err != nil || docs[0].ID != "ship" {
		t.Fatal("exact-name boost was lost")
	}
	// A new shared record is materialized into three authorized scope views.
	file, err := os.OpenFile(paths["shared"], os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString("new,NewConcept,新概念,,A different translation sense\n")
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	next, err := glossary.Load(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(ctx, next, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.IndexEmbeddings(ctx, client, next.Revision, "", 100)
	if err != nil || !updated.Complete || updated.Embedded != 3 || f.Calls.Load() != 11 {
		t.Fatalf("unchanged scoped content was not reused: %#v %v", updated, err)
	}
	for _, test := range []struct {
		id      string
		wantNew bool
	}{{complete.ID, false}, {updated.ID, true}} {
		docs, err := store.HybridSearch(ctx, test.id, "shared", "NewConcept", []float32{0, 0, 1}, 10)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, doc := range docs {
			if doc.ID == "new" {
				found = true
			}
		}
		if found != test.wantNew {
			t.Fatal("in-flight index membership changed")
		}
	}
	if err := os.WriteFile(paths["shared"], []byte("id,en\njita,Jita\n"), 0600); err != nil {
		t.Fatal(err)
	}
	deleted, err := glossary.Load(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(ctx, deleted, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	last, err := store.IndexEmbeddings(ctx, client, deleted.Revision, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	docs, err = store.HybridSearch(ctx, last.ID, "shared", "Raven", []float32{1, 0, 0}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		if doc.ID == "ship" || doc.ID == "new" {
			t.Fatal("deleted concept remained in semantic membership")
		}
	}
}

func TestHybridSDEIsolationAndProfileCompatibility(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sdef := sdetest.New("types")
	defer sdef.Close()
	sdeClient := fixtureClient(t, sdef, "types")
	sdeState, err := store.SyncSDE(ctx, sdeClient)
	if err != nil {
		t.Fatal(err)
	}
	terms, _ := fixtures(t)
	if err := store.Import(ctx, terms, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	f := embeddingtest.New()
	defer f.Close()
	client, err := embedding.New(f.Config())
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.IndexEmbeddings(ctx, client, terms.Revision, sdeState.Generation, 100)
	if err != nil || !index.Complete {
		t.Fatalf("official index: %#v %v", index, err)
	}
	docs, err := store.HybridSearch(ctx, index.ID, "alice", "Raven", []float32{1, 0, 0}, 10)
	if err != nil {
		t.Fatal(err)
	}
	official, custom := false, false
	for _, doc := range docs {
		if doc.Source == "sde" && doc.Names["zh"] == "乌鸦级" {
			official = true
		}
		if doc.ID == "ship" && doc.Names["zh"] == "乌鸦舰" {
			custom = true
		}
		if doc.ID == "private" {
			t.Fatal("private Bob document crossed scope boundary during cosine search")
		}
	}
	if !official || !custom {
		t.Fatalf("official/custom senses not retained: %#v", docs)
	}
	docs, err = store.HybridSearch(ctx, index.ID, "alice", "covert technology", []float32{0, 0, 1}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		if doc.ID == "private" {
			t.Fatal("dense candidate authorization failed")
		}
	}
	if _, err := store.HybridSearch(ctx, index.ID, "alice", "Raven", []float32{1, 0}, 10); err == nil {
		t.Fatal("different query dimensions were accepted")
	}
	other := f.Config()
	other.Model = "different-model"
	otherClient, _ := embedding.New(other)
	state, err := store.EmbeddingIndex(ctx, otherClient.Profile().ID, terms.Revision, sdeState.Generation)
	if err != nil || state.Complete {
		t.Fatal("model change reused an incompatible index")
	}
	if _, err := store.HybridSearch(ctx, state.ID, "alice", "Raven", []float32{1, 0, 0}, 10); err == nil {
		t.Fatal("query fell back to a different model")
	}
	// Unchanged tables across a new release reuse public embeddings.
	sdef.Change(func(state *sdetest.State) { state.Release, state.ETag = "20261128T110709Z", `"new"` })
	newSDE, err := store.SyncSDE(ctx, sdeClient)
	if err != nil {
		t.Fatal(err)
	}
	before := f.Calls.Load()
	reused, err := store.IndexEmbeddings(ctx, client, terms.Revision, newSDE.Generation, 100)
	if err != nil || !reused.Complete || reused.Embedded != 0 || f.Calls.Load() != before {
		t.Fatal("unchanged official translation vectors not reused")
	}
	for _, batch := range f.Inputs() {
		joined := strings.Join(batch, "\n")
		if strings.Contains(joined, "乌鸦舰") && strings.Contains(joined, "SecretEngine") {
			t.Fatal("private scopes were mixed in one provider batch")
		}
	}
}

func TestEmbeddingIndexSingletonAndCancellation(t *testing.T) {
	store := testStore(t)
	terms, _ := fixtures(t)
	if err := store.Import(context.Background(), terms, nil); err != nil {
		t.Fatal(err)
	}
	f := embeddingtest.New()
	defer f.Close()
	arrived, release := f.Block()
	defer release()
	client, _ := embedding.New(f.Config())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100); done <- err }()
	select {
	case <-arrived:
	case <-ctx.Done():
		t.Fatal("indexer did not reach provider")
	}
	busy, err := store.IndexEmbeddings(ctx, client, terms.Revision, "", 100)
	if err != nil || !busy.Busy || f.Calls.Load() != 1 {
		t.Fatal("singleton index lock did not prevent duplicate requests")
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("index cancellation was ignored")
	}
	release()
	index, err := store.IndexEmbeddings(context.Background(), client, terms.Revision, "", 100)
	if err != nil || !index.Complete {
		t.Fatalf("index lock/cache did not recover after cancellation: %#v %v", index, err)
	}
}

func TestHybridCandidateEvaluationHomonymsSlangCJKAndSparseNames(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "terms.csv")
	csv := "id,en,zh,slang,context\n" +
		"ship,Raven,乌鸦级,乌鸦,Caldari battleship\n" +
		"bird,Raven,渡鸦,,Bird not a ship\n" +
		"jita,Jita,吉他,,Solar system\n" +
		"guitar,Guitar,吉他,,Musical instrument\n" +
		"cyno,Cynosural field,诱导力场,开cyno,Informal mixed-language fleet instruction\n" +
		"sparse,,乌鸦舰,,Informal Caldari battleship sense\n"
	if err := os.WriteFile(path, []byte(csv), 0600); err != nil {
		t.Fatal(err)
	}
	terms, err := glossary.Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(ctx, terms, nil); err != nil {
		t.Fatal(err)
	}
	sdef := sdetest.New("types")
	defer sdef.Close()
	official, err := store.SyncSDE(ctx, fixtureClient(t, sdef, "types"))
	if err != nil {
		t.Fatal(err)
	}
	f := embeddingtest.New()
	defer f.Close()
	client, _ := embedding.New(f.Config())
	index, err := store.IndexEmbeddings(ctx, client, terms.Revision, official.Generation, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query string
		ids   []string
	}{
		{"Raven", []string{"ship", "bird"}},
		{"吉他", []string{"jita", "guitar"}},
		{"请开cyno", []string{"cyno"}},
		{"乌鸦舰", []string{"sparse"}},
	} {
		vector, err := client.Query(ctx, test.query)
		if err != nil {
			t.Fatal(err)
		}
		docs, err := store.HybridSearch(ctx, index.ID, "shared", test.query, vector, 20)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, doc := range docs {
			found[doc.ID] = true
		}
		for _, id := range test.ids {
			if !found[id] {
				t.Fatalf("candidate recall for %q missed %s", test.query, id)
			}
		}
		if test.query == "乌鸦舰" {
			fallback := false
			for _, doc := range docs {
				if doc.Source == "sde" && doc.Names["en"] == "Raven" && doc.Names["fr"] == "Raven" {
					fallback = true
				}
				if doc.ID == "sparse" && doc.Names["fr"] != "" {
					t.Fatal("missing translation invented or senses merged")
				}
			}
			if !fallback {
				t.Fatal("official fallback candidate missing for sparse glossary")
			}
		}
	}
}

func TestHybridTraceScoresAndBootstrapCountsStayScoped(t *testing.T) {
	store := testStore(t)
	terms, _ := fixtures(t)
	if err := store.Import(context.Background(), terms, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	fixture := embeddingtest.New()
	defer fixture.Close()
	client, err := embedding.New(fixture.Config())
	if err != nil {
		t.Fatal(err)
	}
	index, err := store.IndexEmbeddings(context.Background(), client, terms.Revision, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	ctx, trace := debugtrace.New(context.Background())
	vector, err := client.Query(ctx, "trade hub")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.HybridSearch(ctx, index.ID, "alice", "trade hub", vector, 10); err != nil {
		t.Fatal(err)
	}
	events, _ := trace.Snapshot()
	raw, _ := json.Marshal(events)
	if !strings.Contains(string(raw), "cosine_similarity") || !strings.Contains(string(raw), "fusion_score") ||
		strings.Contains(string(raw), "Private mixed-language slang") {
		t.Fatal("hybrid trace omitted scores or leaked another scope")
	}
	counts, err := store.EmbeddingCounts(ctx, index.ID, "alice")
	if err != nil || counts["documents"] != 2 || counts["embedded"] != 2 {
		t.Fatalf("bootstrap counts crossed scopes: %v %v", counts, err)
	}
}
