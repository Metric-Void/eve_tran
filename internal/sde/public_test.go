package sde_test

import (
	"context"
	"os"
	"testing"
	"time"

	"eve-tran/internal/sde"
)

// Public schema/data compatibility only; no DB or model configuration is loaded.
func TestAdditionalPublicTables(t *testing.T) {
	if os.Getenv("EVE_TRAN_SDE_SMOKE") != "1" {
		t.Skip("set EVE_TRAN_SDE_SMOKE=1 to download public CCP translation tables")
	}
	client, err := sde.NewClient(sde.Options{
		ManifestURL:    "https://sde.evetech.net/tranquility/latest/",
		Tables:         []string{"shipTreeGroups", "accountingEntryTypes", "metaGroups", "npcCharacters"},
		RequestTimeout: 2 * time.Minute, MaxTableBytes: 64 << 20, MaxRecords: 100000,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	manifest, _, _, err := client.FetchManifest(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range client.Tables() {
		documents := 0
		count, _, err := client.StreamTable(ctx, manifest, table, func(record sde.Record) error {
			if record.Searchable {
				doc := sde.Flatten(table, record, sde.Dictionary{})
				if doc.Names["en"] == "" || doc.Context == "" {
					t.Fatal("missing translation data")
				}
				documents++
			}
			return nil
		})
		if err != nil || count == 0 || documents == 0 {
			t.Fatalf("%s: records=%d documents=%d error=%v", table, count, documents, err)
		}
		t.Logf("release=%s table=%s records=%d documents=%d", manifest.Release, table, count, documents)
	}
}
