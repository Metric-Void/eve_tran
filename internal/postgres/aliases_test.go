package postgres

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"eve-tran/internal/glossary"
	"eve-tran/internal/sdetest"

	"github.com/jackc/pgx/v5"
)

func TestAliasListsProjectAndSearchIndividually(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aliases.csv")
	if err := os.WriteFile(path, []byte("en,zh,slang,context\nDPS,DPS,\"damage per second, 秒伤, 输出位, 火力位, 秒伤\",damage role\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := glossary.Load(map[string]string{"aliases": path})
	if err != nil {
		t.Fatal(err)
	}
	for at := 0; at < 2; at++ {
		if err := store.Import(ctx, snapshot, []string{"aliases"}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_names WHERE generation=$1 AND scope='aliases' AND kind='slang'`, snapshot.Revision).Scan(&count); err != nil || count != 4 {
		t.Fatalf("alias projection: count=%d err=%v", count, err)
	}
	for _, query := range []string{"damage per second", "秒伤", "输出位", "火力位"} {
		docs, err := store.searchDictionary(ctx, snapshot.Revision, "aliases", "", query, 10)
		if err != nil || len(docs) != 1 || len(docs[0].Slang) != 4 || docs[0].Names["en"] != "DPS" {
			t.Fatalf("independent alias %q: %v %v", query, docs, err)
		}
	}
	var combined int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_names WHERE generation=$1 AND kind='slang' AND name LIKE '%,%'`, snapshot.Revision).Scan(&combined); err != nil || combined != 0 {
		t.Fatal("CSV alias list was projected as a single lookup name")
	}
}

func TestAliasMigrationBackfillsHistoricalScalarDocuments(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, sdetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(736294018);
		CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
		CREATE TABLE schema_migrations(version text PRIMARY KEY,applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() >= "006_glossary_alias_lists.sql" {
			break
		}
		sql, err := migrations.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES($1)`, file.Name()); err != nil {
			t.Fatal(err)
		}
	}
	const legacy = `{"id":"row","names":{"en":"DPS"},"slang":" dps, 秒伤, dps, ","context":"legacy"}`
	if _, err := tx.Exec(ctx, `INSERT INTO glossary_generations(revision) VALUES('legacy');
		INSERT INTO glossary_documents(generation,scope,document_id,document,tokens,content_hash)
		VALUES('legacy','a','row','`+legacy+`','{}','`+strings.Repeat("0", 64)+`')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `SELECT name FROM glossary_names WHERE generation='legacy' AND kind='slang' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"dps", "秒伤"}) {
		t.Fatalf("legacy aliases not rebuilt individually: %v", got)
	}
	var preserved string
	if err := conn.QueryRow(ctx, `SELECT document->>'slang' FROM glossary_documents WHERE generation='legacy'`).Scan(&preserved); err != nil || preserved != " dps, 秒伤, dps, " {
		t.Fatal("migration modified historical source documents")
	}
}
