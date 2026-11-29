package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/embeddingtest"
	"eve-tran/internal/sdetest"
	"eve-tran/internal/translation"

	"gopkg.in/yaml.v3"
)

func waitSnapshot(t *testing.T, store *Store, ready func(*Snapshot) bool) *Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if snapshot := store.Current(); ready(snapshot) {
			return snapshot
		}
		select {
		case <-ctx.Done():
			t.Fatal("asynchronous runtime activation timed out")
		case <-ticker.C:
		}
	}
}

func TestEmbeddingRuntimeAtomicActivationLastGoodAndReload(t *testing.T) {
	t.Setenv("EVE_TRAN_DATABASE_URL", sdetest.DatabaseURL(t))
	sdef := sdetest.New("types")
	t.Cleanup(sdef.Close)
	f := embeddingtest.New()
	t.Cleanup(f.Close)
	arrived, release := f.Block()
	t.Cleanup(release)
	cfg := config.Defaults()
	cfg.Retrieval.Mode = "hybrid" // Explicitly exercise the optional vector path.
	cfg.SDE.Enabled, cfg.SDE.ManifestURL, cfg.SDE.Tables = true, sdef.URL(), []string{"types"}
	cfg.Embedding = f.Config()
	path := filepath.Join(t.TempDir(), "config.yaml")
	write := func() {
		t.Helper()
		data, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	store, err := New(context.Background(), path, func(context.Context, config.LLM) (translation.Translator, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("SDE bootstrap did not wake embedding indexer")
	}
	bootstrap := store.Current()
	if !bootstrap.AwaitingEmbeddings() || bootstrap.HasEmbeddings() {
		t.Fatal("partial initial index was advertised")
	}
	release()
	first := waitSnapshot(t, store, func(s *Snapshot) bool { return s.HasEmbeddings() })
	if first.GroundingMode() != "hybrid_sde_database" || bootstrap.HasEmbeddings() {
		t.Fatal("complete hybrid snapshot was not atomically activated")
	}
	docs, err := first.Searcher("shared").Search(context.Background(), "strike vessel", 10)
	if err != nil || len(docs) != 1 || docs[0].Names["zh"] != "乌鸦级" {
		t.Fatalf("runtime did not use real HTTP query embeddings: %#v %v", docs, err)
	}
	// Subsequent explicit refreshes exercise failure paths without time-based races.
	store.mu.Lock()
	store.sdeCancel()
	store.embeddingCancel()
	store.mu.Unlock()
	store.workers.Wait()
	sdef.Change(func(state *sdetest.State) {
		state.Release, state.ETag, state.Versions["types"] = "20261128T110709Z", `"next"`, "v2"
		state.Tables["types"][1]["name"] = map[string]string{"en": "Raven", "zh": "新版乌鸦级"}
	})
	store.refreshSDE(context.Background(), first.sdeClient, 5*time.Second)
	if !store.Current().HasEmbeddings() || store.Current().sdeState.Generation != first.sdeState.Generation {
		t.Fatal("new SDE was mixed with an old vector manifest")
	}
	f.FailAt.Store(f.Calls.Load() + 1)
	store.refreshEmbeddings(context.Background(), first.embedder, cfg.Embedding)
	if !store.Current().HasEmbeddings() || store.Current().index.ID != first.index.ID {
		t.Fatal("indexing failure discarded last-good hybrid pair")
	}
	store.refreshEmbeddings(context.Background(), first.embedder, cfg.Embedding)
	next := store.Current()
	if next.index.ID == first.index.ID || next.sdeState.Generation == first.sdeState.Generation {
		t.Fatal("updated complete hybrid pair not activated")
	}
	for snapshot, want := range map[*Snapshot]string{first: "乌鸦级", next: "新版乌鸦级"} {
		docs, err := snapshot.Searcher("shared").Search(context.Background(), "strike vessel", 10)
		if err != nil || len(docs) != 1 || docs[0].Names["zh"] != want {
			t.Fatalf("search generation not pinned: %#v %v", docs, err)
		}
	}
	// Changing preprocessing must not silently use an old vector space.
	arrived, reloadRelease := f.Block()
	defer reloadRelease()
	cfg.Embedding.QueryPrefix = "query: "
	write()
	if err := store.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !store.Current().AwaitingEmbeddings() {
		t.Fatal("incompatible profile was considered ready")
	}
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("profile reindex did not start")
	}
	reloadRelease()
	changed := waitSnapshot(t, store, func(s *Snapshot) bool { return s.HasEmbeddings() })
	if changed.embedder.Profile().ID == first.embedder.Profile().ID || changed.index.ID == next.index.ID {
		t.Fatal("preprocessing change reused an incompatible generation")
	}
	cfg.Embedding.Enabled = false
	write()
	if err := store.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.Current().HasEmbeddings() || store.Current().AwaitingEmbeddings() || store.Current().GroundingMode() != "sde_database" {
		t.Fatal("disabled embeddings did not restore lexical mode")
	}
	before := f.Calls.Load()
	if _, err := store.Current().Searcher("shared").Search(context.Background(), "Raven", 10); err != nil {
		t.Fatal(err)
	}
	if f.Calls.Load() != before {
		t.Fatal("disabled embeddings made an external request")
	}
}
