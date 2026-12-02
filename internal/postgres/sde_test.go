package postgres

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/glossary"
	"eve-tran/internal/sde"
	"eve-tran/internal/sdetest"
)

func fixtureClient(t *testing.T, fixture *sdetest.Fixture, tables ...string) *sde.Client {
	t.Helper()
	client, err := sde.NewClient(sde.Options{
		ManifestURL: fixture.URL(), Tables: tables, RequestTimeout: 5 * time.Second,
		MaxTableBytes: 1 << 20, MaxRecords: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestAdditionalSDETablesAreRetrievable(t *testing.T) {
	store := testStore(t)
	tables := []string{"shipTreeGroups", "accountingEntryTypes", "metaGroups", "npcCharacters"}
	fixture := sdetest.New(tables...)
	defer fixture.Close()
	state, err := store.SyncSDE(context.Background(), fixtureClient(t, fixture, tables...))
	if err != nil || state.Documents != 4 || state.UpdatedTables != 4 {
		t.Fatalf("additional table import: %#v %v", state, err)
	}
	for _, name := range []string{"轻型护卫舰", "未定义", "一级科技", "达米·希尔"} {
		docs, err := store.searchDictionary(context.Background(), "", "", state.Generation, name, 10)
		found := false
		for _, doc := range docs {
			found = found || doc.Names["zh"] == name
		}
		if err != nil || !found {
			t.Fatalf("new localized entry not retrievable: %s %v", name, err)
		}
	}
}

func TestChineseEntityRetrievalRecoversBaseGroupAndOfficialAlias(t *testing.T) {
	store := testStore(t)
	fixture := sdetest.New("types", "groups", "mapRegions")
	defer fixture.Close()
	fixture.Change(func(state *sdetest.State) {
		state.Tables["types"] = []map[string]any{
			{"typeID": 34562, "name": map[string]string{"en": "Typhoon", "zh": "台风级"}, "published": true},
			{"typeID": 1, "name": map[string]string{"en": "Typhoon Halcyon Dawn SKIN", "zh": "台风级寂静黎明涂装"}, "published": true},
			{"typeID": 2, "name": map[string]string{"en": "Soil", "ja": "土", "zh": "土壤"}, "published": true},
		}
		state.Tables["groups"] = []map[string]any{{"groupID": 1, "name": map[string]string{"en": "Marauder", "zh": "掠夺舰"}, "published": true}}
		state.Tables["mapRegions"] = []map[string]any{{"regionID": 1, "name": map[string]string{"en": "Pochven", "zh": "波赫文"}}}
	})
	state, err := store.SyncSDE(context.Background(), fixtureClient(t, fixture, "types", "groups", "mapRegions"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "words.csv")
	if err := os.WriteFile(path, []byte("id,en,zh\npochven,Pochven,故土\n"), 0600); err != nil {
		t.Fatal(err)
	}
	terms, err := glossary.Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(context.Background(), terms, []string{"shared"}); err != nil {
		t.Fatal(err)
	}
	docs, err := store.searchDictionary(context.Background(), terms.Revision, "shared", state.Generation, "开着台风进故土 762掠夺不及吾", 20)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, doc := range docs {
		if doc.Names["en"] == "Typhoon" {
			found["typhoon"] = true
		}
		if doc.Source == "sde" && doc.Names["en"] == "Marauder" {
			found["marauder"] = true
		}
		if doc.Source == "sde" && doc.Names["en"] == "Pochven" && doc.Names["zh"] == "波赫文" {
			found["official_pochven"] = true
		}
		if doc.Names["en"] == "Soil" {
			t.Fatal("one-character Japanese alias polluted Chinese retrieval")
		}
	}
	for _, target := range []string{"typhoon", "marauder", "official_pochven"} {
		if !found[target] {
			t.Fatalf("missing %s from %#v", target, docs)
		}
	}
}

func TestSDEFlattenReuseDependenciesDeletionAndPinning(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	fixture := sdetest.New("types", "groups", "categories")
	defer fixture.Close()
	client := fixtureClient(t, fixture, "types", "groups", "categories")
	first, err := store.SyncSDE(ctx, client)
	if err != nil || first.UpdatedTables != 3 || first.Documents != 3 {
		t.Fatalf("initial import: %#v %v", first, err)
	}
	docs, err := store.searchDictionary(ctx, "", "", first.Generation, "Raven", 10)
	if err != nil || len(docs) != 1 || docs[0].Names["zh"] != "乌鸦级" ||
		!strings.Contains(docs[0].Context, "Battleship") || !strings.Contains(docs[0].Context, "Ship") {
		t.Fatalf("flat translation: %#v %v", docs, err)
	}
	data, _ := json.Marshal(docs[0])
	for _, unwanted := range []string{`"links"`, `"typeID"`, `"groupID"`, "638", "type:"} {
		if strings.Contains(string(data), unwanted) {
			t.Fatalf("game identity leaked: %s", unwanted)
		}
	}
	unchanged, err := store.SyncSDE(ctx, client)
	if err != nil || !unchanged.NotModified || unchanged.Generation != first.Generation ||
		fixture.Hits("types.jsonl") != 1 {
		t.Fatalf("ETag reuse: %#v %v", unchanged, err)
	}
	// Same build number, new release: buildNumber must not act as identity.
	fixture.Change(func(state *sdetest.State) {
		state.Release, state.ETag = "20261128T110709Z", `"fixture-v2"`
	})
	reused, err := store.SyncSDE(ctx, client)
	if err != nil || reused.Generation == first.Generation || reused.ReusedTables != 3 || reused.DownloadedTables != 0 {
		t.Fatalf("table reuse across releases: %#v %v", reused, err)
	}
	// Parent names change but type version does not: refresh derived context.
	fixture.Change(func(state *sdetest.State) {
		state.Release, state.ETag = "20261129T110709Z", `"fixture-v3"`
		state.Versions["groups"] = "v2"
		state.Tables["groups"][0]["name"] = map[string]string{"en": "Missile battleship"}
	})
	derived, err := store.SyncSDE(ctx, client)
	if err != nil || derived.UpdatedTables != 2 || derived.ReusedTables != 1 || derived.DownloadedTables != 3 {
		t.Fatalf("parent invalidation: %#v %v", derived, err)
	}
	docs, err = store.searchDictionary(ctx, "", "", derived.Generation, "Raven", 10)
	if err != nil || len(docs) != 1 || !strings.Contains(docs[0].Context, "Missile battleship") {
		t.Fatalf("derived context was stale: %#v %v", docs, err)
	}
	fixture.Change(func(state *sdetest.State) {
		state.Release, state.ETag = "20261130T110709Z", `"fixture-v4"`
		state.Versions["types"] = "v2"
		state.Tables["types"] = []map[string]any{
			{"typeID": 639, "name": map[string]string{"en": "Tempest", "zh": "狂暴级"}, "published": true},
		}
	})
	next, err := store.SyncSDE(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	docs, err = store.searchDictionary(ctx, "", "", next.Generation, "Raven", 10)
	if err != nil || len(docs) != 0 {
		t.Fatalf("deleted translation retained: %#v %v", docs, err)
	}
	docs, err = store.searchDictionary(ctx, "", "", first.Generation, "Raven", 10)
	if err != nil || len(docs) != 1 || strings.Contains(docs[0].Context, "Missile battleship") {
		t.Fatal("old request generation was mutated")
	}
}

func TestSDEFailurePreservesLastGoodAndRollsBackStaging(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	fixture := sdetest.New("types", "groups", "categories")
	defer fixture.Close()
	client := fixtureClient(t, fixture, "types", "groups", "categories")
	first, err := store.SyncSDE(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Change(func(state *sdetest.State) {
		state.Release, state.ETag = "20261128T110709Z", `"fixture-v2"`
		state.Versions["groups"], state.Versions["types"] = "v2", "v2"
		state.Raw["/tranquility/"+state.Release+"/types.jsonl"] = `{"typeID":"bad"}`
	})
	if _, err := store.SyncSDE(ctx, client); err == nil {
		t.Fatal("malformed table activated")
	}
	active, err := store.ActiveSDE(ctx, client.SourceID())
	if err != nil || active != first.SDEState {
		t.Fatalf("last-good pointer changed: %#v %v", active, err)
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM sde_tables`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("failed staging left partial tables: %d %v", count, err)
	}
	fixture.Change(func(state *sdetest.State) {
		delete(state.Raw, "/tranquility/"+state.Release+"/types.jsonl")
		state.Failures["/tranquility/"+state.Release+"/types.jsonl"] = http.StatusGone
	})
	before := fixture.Hits("/latest/")
	if _, err := store.SyncSDE(ctx, client); err == nil || fixture.Hits("/latest/")-before != 2 {
		t.Fatal("expired releases must restart once, then fail within the retry budget")
	}
	fixture.Change(func(state *sdetest.State) { state.Failures = map[string]int{} })
	if _, err := store.SyncSDE(ctx, client); err != nil {
		t.Fatal("failed import did not release singleton lock:", err)
	}
}

func TestSDESingletonSynchronization(t *testing.T) {
	store := testStore(t)
	fixture := sdetest.New("types")
	defer fixture.Close()
	client := fixtureClient(t, fixture, "types")
	gate, arrived := make(chan struct{}), make(chan struct{}, 1)
	fixture.Change(func(state *sdetest.State) {
		path := "/tranquility/" + state.Release + "/types.jsonl"
		state.Gates[path], state.Arrivals[path] = gate, arrived
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := store.SyncSDE(ctx, client); done <- err }()
	select {
	case <-arrived:
	case <-ctx.Done():
		close(gate)
		t.Fatal("first synchronizer did not reach table")
	}
	result, err := store.SyncSDE(ctx, client)
	close(gate)
	if err != nil || !result.Busy {
		t.Fatalf("second synchronizer was not excluded: %#v %v", result, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSDEGroundingKeepsSensesAndTenantIsolation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	fixture := sdetest.New("types")
	defer fixture.Close()
	client := fixtureClient(t, fixture, "types")
	result, err := store.SyncSDE(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := fixtures(t)
	if err := store.Import(ctx, snapshot, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	docs, err := store.searchDictionary(ctx, snapshot.Revision, "alice", result.Generation, "乌鸦舰 Raven", 10)
	if err != nil || len(docs) != 2 || docs[0].Names["zh"] != "乌鸦舰" ||
		docs[1].Source != "sde" || docs[1].Names["zh"] != "乌鸦级" {
		t.Fatalf("distinct custom/official senses: %#v %v", docs, err)
	}
	docs, err = store.searchDictionary(ctx, snapshot.Revision, "alice", result.Generation, "SecretEngine", 10)
	if err != nil || len(docs) != 0 {
		t.Fatal("SDE composition exposed another tenant's terminology")
	}
}
