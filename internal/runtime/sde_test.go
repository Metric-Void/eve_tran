package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/sdetest"
	"eve-tran/internal/translation"

	"gopkg.in/yaml.v3"
)

func TestSDERuntimeBootstrapReloadAndGenerationPinning(t *testing.T) {
	t.Setenv("EVE_TRAN_DATABASE_URL", sdetest.DatabaseURL(t))
	fixture := sdetest.New("types")
	t.Cleanup(fixture.Close)
	gate, arrived := make(chan struct{}), make(chan struct{}, 1)
	fixture.Change(func(state *sdetest.State) {
		state.Gates["/tranquility/latest/"], state.Arrivals["/tranquility/latest/"] = gate, arrived
	})
	cfg := config.Defaults()
	cfg.SDE.Enabled, cfg.SDE.ManifestURL, cfg.SDE.Tables = true, fixture.URL(), []string{"types"}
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
	store, err := New(context.Background(), path,
		func(context.Context, config.LLM) (translation.Translator, error) { return nil, nil })
	if err != nil {
		close(gate)
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	bootstrap := store.Current()
	if !bootstrap.AwaitingSDE() || bootstrap.HasSDE() {
		t.Fatal("empty database incorrectly advertised SDE availability")
	}
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("startup synchronization did not start")
	}
	close(gate)
	// Wait only inside the test for the asynchronous startup activation.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !store.Current().HasSDE() {
		select {
		case <-deadline.C:
			t.Fatal("startup dataset was not activated")
		case <-ticker.C:
		}
	}
	first := store.Current()
	if first.GroundingMode() != "dictionary_sde" || bootstrap.HasSDE() {
		t.Fatal("bootstrap snapshot was mutated")
	}
	// Stop the periodic worker so subsequent refreshes are deterministic.
	store.mu.Lock()
	store.sdeCancel()
	store.mu.Unlock()
	store.workers.Wait()
	fixture.Change(func(state *sdetest.State) {
		state.ETag, state.Release, state.Versions["types"] = `"next"`, "20261128T110709Z", "v2"
		state.Tables["types"][1]["name"] = map[string]string{"en": "Raven", "zh": "新版乌鸦级"}
	})
	store.refreshSDE(context.Background(), first.sdeClient, 5*time.Second)
	next := store.Current()
	for snapshot, want := range map[*Snapshot]string{first: "乌鸦级", next: "新版乌鸦级"} {
		docs, err := snapshot.Searcher("shared").Search(context.Background(), "Raven", 10)
		if err != nil || len(docs) != 1 || docs[0].Names["zh"] != want {
			t.Fatalf("request generation not pinned: %#v %v", docs, err)
		}
	}
	fixture.Change(func(state *sdetest.State) { state.Raw["/tranquility/latest/"] = "invalid" })
	store.refreshSDE(context.Background(), next.sdeClient, 5*time.Second)
	if store.Current() != next || !next.HasSDE() {
		t.Fatal("failed refresh discarded last-good snapshot")
	}
	cfg.SDE.Tables = []string{"npcStations"}
	write()
	if err := store.Reload(context.Background()); err == nil || store.Current() != next {
		t.Fatal("invalid SDE reload replaced runtime")
	}
	cfg.SDE.Enabled, cfg.SDE.Tables = false, []string{"types"}
	write()
	if err := store.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.Current().HasSDE() || store.Current().AwaitingSDE() ||
		!strings.HasSuffix(store.Current().GroundingMode(), "glossary") {
		t.Fatal("disabling SDE did not restore glossary-only mode")
	}
	// A stale worker cannot publish over a newer configuration.
	fixture.Change(func(state *sdetest.State) { delete(state.Raw, "/tranquility/latest/") })
	store.refreshSDE(context.Background(), next.sdeClient, 5*time.Second)
	if store.Current().HasSDE() {
		t.Fatal("old worker published across reload")
	}
}
