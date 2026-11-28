package postgres

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/glossary"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("EVE_TRAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run with Docker Compose to exercise PostgreSQL/pgvector")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("could not connect to the Compose test database")
	}
	schema := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	query := u.Query()
	query.Set("search_path", schema+",public")
	u.RawQuery = query.Encode()
	store, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Only the uniquely named schema created by this test is removed.
		_, _ = root.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		_ = root.Close(ctx)
	})
	return store
}

func fixtures(t *testing.T) (*glossary.Snapshot, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for scope, data := range map[string]string{
		"shared": "id,en,zh,slang,context\nship,Raven,乌鸦级,乌鸦,Caldari battleship\njita,Jita,吉他,,Solar system\n",
		"alice":  "id,zh,slang,context\nship,乌鸦舰,,Use only in informal fleet chat\n",
		"bob":    "id,en,slang,context\nprivate,SecretEngine,开cyno,Private mixed-language slang\n",
	} {
		paths[scope] = filepath.Join(dir, scope+".csv")
		if err := os.WriteFile(paths[scope], []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := glossary.Load(paths)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, paths
}

func TestImportIsolationSlangAndVersions(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	snapshot, paths := fixtures(t)
	for i := 0; i < 2; i++ {
		if err := store.Import(ctx, snapshot, []string{"alice", "bob"}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_documents`).Scan(&count); err != nil || count != 7 {
		t.Fatalf("idempotent materialization: count=%d error=%v", count, err)
	}
	docs, err := store.Scoped(snapshot.Revision, "alice").Search(ctx, "Raven", 10)
	if err != nil || len(docs) != 1 || docs[0].Names["zh"] != "乌鸦舰" || docs[0].Slang != "乌鸦" {
		t.Fatalf("scoped fallback/slang: %#v %v", docs, err)
	}
	docs, err = store.Scoped(snapshot.Revision, "alice").Search(ctx, "SecretEngine 开cyno", 10)
	if err != nil || len(docs) != 0 {
		t.Fatalf("tenant isolation: %#v %v", docs, err)
	}
	docs, err = store.Scoped(snapshot.Revision, "bob").Search(ctx, "请开cyno", 10)
	if err != nil || len(docs) != 1 || docs[0].ID != "private" {
		t.Fatalf("mixed-language slang retrieval: %#v %v", docs, err)
	}
	if err := os.WriteFile(paths["shared"], []byte("id,en\njita,Jita\n"), 0600); err != nil {
		t.Fatal(err)
	}
	next, err := glossary.Load(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(ctx, next, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	current, err := store.Scoped(next.Revision, "shared").Search(ctx, "Raven", 10)
	if err != nil || len(current) != 0 {
		t.Fatal("new generation did not reflect deletion")
	}
	old, err := store.Scoped(snapshot.Revision, "shared").Search(ctx, "Raven", 10)
	if err != nil || len(old) != 1 {
		t.Fatal("old in-flight generation was modified")
	}
}

func TestPGVectorRankingAndModelDimensionIsolation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	snapshot, _ := fixtures(t)
	if err := store.Import(ctx, snapshot, []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		scope, id, model string
		vector           []float32
	}{
		{"shared", "ship", "test-v1", []float32{1, 0, 0}},
		{"shared", "jita", "test-v1", []float32{0, 1, 0}},
		{"bob", "private", "test-v1", []float32{1, 0, 0}},
		{"shared", "ship", "test-v2", []float32{0, 1, 0, 0}},
	} {
		if err := store.PutEmbedding(ctx, snapshot.Revision, row.scope, row.id, row.model, row.vector); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := store.Search(ctx, snapshot.Revision, "shared", "unrelated", 2,
		&VectorQuery{Model: "test-v1", Vector: []float32{1, 0, 0}})
	if err != nil || len(docs) != 2 || docs[0].ID != "ship" {
		t.Fatalf("actual pgvector cosine ranking: %#v %v", docs, err)
	}
	for _, embedding := range []*VectorQuery{
		{Model: "not-indexed", Vector: []float32{1, 0, 0}},
		{Model: "test-v1", Vector: []float32{1, 0, 0, 0}},
	} {
		docs, err := store.Search(ctx, snapshot.Revision, "shared", "unrelated", 2, embedding)
		if err != nil || len(docs) != 0 {
			t.Fatalf("incompatible embedding leaked into results: %#v %v", docs, err)
		}
	}
	docs, err = store.Search(ctx, snapshot.Revision, "alice", "unrelated", 2,
		&VectorQuery{Model: "test-v1", Vector: []float32{1, 0, 0}})
	if err != nil || len(docs) != 0 {
		t.Fatal("dense retrieval crossed scope boundaries")
	}
	docs, err = store.Search(ctx, snapshot.Revision, "shared", "Raven", 2,
		&VectorQuery{Model: "test-v1", Vector: []float32{0, 1, 0}})
	if err != nil || docs[0].ID != "ship" {
		t.Fatal("exact candidate boost was lost during rank fusion")
	}
	if err := store.PutEmbedding(ctx, snapshot.Revision, "shared", "ship", "zero", []float32{0, 0, 0}); err == nil {
		t.Fatal("zero cosine vector accepted")
	}
}

func TestImportRollsBack(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.pool.Exec(ctx, `ALTER TABLE glossary_documents ADD CONSTRAINT fixture_reject CHECK(document_id <> 'forbidden')`); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "terms.csv")
	if err := os.WriteFile(path, []byte("id,en\nallowed,Raven\nforbidden,Jita\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := glossary.Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Import(ctx, snapshot, nil); err == nil {
		t.Fatal("fixture constraint did not reject import")
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_generations`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed import left a partial generation")
	}
}
