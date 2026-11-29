package postgres

import (
	"context"
	"testing"

	"eve-tran/internal/sdetest"
	"eve-tran/internal/termbase"
)

func TestDictionaryNameProjectionAndPinnedGeneration(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	terms, _ := fixtures(t)
	if err := store.Import(ctx, terms, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	var name, kind string
	if err := store.pool.QueryRow(ctx, `SELECT name,kind FROM glossary_names
		WHERE generation=$1 AND scope='bob' AND kind='slang' LIMIT 1`, terms.Revision).Scan(&name, &kind); err != nil {
		t.Fatal(err)
	}
	var aliceNames, bobNames int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_names WHERE generation=$1 AND scope='alice'`, terms.Revision).Scan(&aliceNames); err != nil {
		t.Fatal(err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_names WHERE generation=$1 AND scope='bob'`, terms.Revision).Scan(&bobNames); err != nil {
		t.Fatal(err)
	}
	if name == "" || kind != "slang" || aliceNames == 0 || bobNames == 0 {
		t.Fatal("missing scoped names/slang projection")
	}
	fixture := sdetest.New("types", "groups", "mapRegions")
	defer fixture.Close()
	state, err := store.SyncSDE(ctx, fixtureClient(t, fixture, "types", "groups", "mapRegions"))
	if err != nil {
		t.Fatal(err)
	}
	var official string
	if err := store.pool.QueryRow(ctx, `SELECT n.name FROM sde_names n
		JOIN sde_dataset_tables d USING(table_key) WHERE d.generation=$1
		AND n.normalized_name='raven' AND n.language='en'`, state.Generation).Scan(&official); err != nil {
		t.Fatal(err)
	}
	if official != "Raven" {
		t.Fatal("name not projected separately from context")
	}
	entries, err := store.DictionaryEntries(ctx, state.Generation)
	if err != nil {
		t.Fatal(err)
	}
	index, err := termbase.New(ctx, entries)
	if err != nil {
		t.Fatal(err)
	}
	result, err := (termbase.Engine{Public: index, Options: termbase.Defaults()}).Lookup(ctx, "Raven")
	if err != nil || len(result.Terms()) != 1 || result.Terms()[0].Names["zh"] != "乌鸦级" {
		t.Fatalf("dictionary lookup: %+v %v", result, err)
	}
	unknown, err := store.DictionaryEntries(ctx, "not-a-generation")
	if err != nil || len(unknown) != 0 {
		t.Fatal("generation isolation failed")
	}
}
