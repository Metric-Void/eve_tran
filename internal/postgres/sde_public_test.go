package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"eve-tran/internal/sde"
)

// This opt-in smoke downloads public CCP data only. It never loads provider
// configuration or credentials and never calls a model/embedding endpoint.
func TestSDEPublicImport(t *testing.T) {
	if os.Getenv("EVE_TRAN_SDE_SMOKE") != "1" {
		t.Skip("set EVE_TRAN_SDE_SMOKE=1 explicitly to download the public SDE")
	}
	store := testStore(t)
	client, err := sde.NewClient(sde.Options{
		ManifestURL: "https://sde.evetech.net/tranquility/latest/",
		Tables:      sde.DefaultTables(), RequestTimeout: 2 * time.Minute,
		MaxTableBytes: 512 << 20, MaxRecords: 500000,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	result, err := store.SyncSDE(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if result.Documents == 0 || result.UpdatedTables != len(sde.DefaultTables()) {
		t.Fatalf("incomplete public SDE import: %#v", result)
	}
	for _, query := range []string{"Raven", "Jita"} {
		docs, err := store.searchDictionary(ctx, "", "", result.Generation, query, 20)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, doc := range docs {
			if doc.Names["en"] == query && doc.Names["zh"] != "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("official multilingual candidate missing for %s", query)
		}
	}
	again, err := store.SyncSDE(ctx, client)
	if err != nil || again.Generation != result.Generation ||
		(!again.NotModified && again.DownloadedTables != 0) {
		t.Fatalf("public import was not reusable: %#v %v", again, err)
	}
	t.Logf("release=%s tables=%d source_records=%d translation_documents=%d",
		result.Release, result.UpdatedTables, result.Records, result.Documents)
}
