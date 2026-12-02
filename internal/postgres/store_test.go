package postgres

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/glossary"
	"eve-tran/internal/termbase"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("EVE_TRAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run with Docker Compose to exercise PostgreSQL")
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
		if err := store.Import(ctx, snapshot, []string{"shared", "alice", "bob"}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_documents`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("idempotent materialization: count=%d error=%v", count, err)
	}
	docs, err := store.searchDictionary(ctx, snapshot.Revision, "alice", "", "乌鸦舰", 10)
	if err != nil || len(docs) != 1 || docs[0].Names["zh"] != "乌鸦舰" || len(docs[0].Slang) != 0 || docs[0].Names["en"] != "" {
		t.Fatalf("independent scope fields: %#v %v", docs, err)
	}
	docs, err = store.searchDictionaries(ctx, snapshot.Revision, []string{"shared", "alice"}, "", "Raven 乌鸦舰", 10)
	if err != nil || len(docs) != 2 || docs[0].Glossary == docs[1].Glossary {
		t.Fatalf("duplicate IDs across scopes collapsed: %v %v", docs, err)
	}
	docs, err = store.searchDictionary(ctx, snapshot.Revision, "alice", "", "SecretEngine 开cyno", 10)
	if err != nil || len(docs) != 0 {
		t.Fatalf("tenant isolation: %#v %v", docs, err)
	}
	docs, err = store.searchDictionary(ctx, snapshot.Revision, "bob", "", "请开cyno", 10)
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
	if err := store.Import(ctx, next, []string{"shared", "alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	current, err := store.searchDictionary(ctx, next.Revision, "shared", "", "Raven", 10)
	if err != nil || len(current) != 0 {
		t.Fatal("new generation did not reflect deletion")
	}
	old, err := store.searchDictionary(ctx, snapshot.Revision, "shared", "", "Raven", 10)
	if err != nil || len(old) != 1 {
		t.Fatal("old in-flight generation was modified")
	}
}

func TestImportDoesNotInventSharedScope(t *testing.T) {
	store := testStore(t)
	snapshot, _ := fixtures(t)
	ctx := context.Background()
	if err := store.Import(ctx, snapshot, []string{"alice"}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_documents WHERE generation=$1 AND scope <> 'alice'`, snapshot.Revision).Scan(&count); err != nil || count != 0 {
		t.Fatalf("import materialized implicit scope: count=%d err=%v", count, err)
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
	if err := store.Import(ctx, snapshot, []string{"shared"}); err == nil {
		t.Fatal("fixture constraint did not reject import")
	}
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_generations`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed import left a partial generation")
	}
}

func TestIDFreeCSVImportsAndProjectsNames(t *testing.T) {
	store := testStore(t)
	path := filepath.Join(t.TempDir(), "terms.csv")
	if err := os.WriteFile(path, []byte("en,zh,slang\nInterdictor,轻型拦截舰,轻拦\nInterdictor,轻型拦截舰,Dictor\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := glossary.Load(map[string]string{"shared": path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Import(ctx, snapshot, []string{"shared"}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"轻拦", "Dictor"} {
		docs, err := store.searchDictionary(ctx, snapshot.Revision, "shared", "", query, 10)
		if err != nil || len(docs) == 0 || docs[0].Names["en"] != "Interdictor" {
			t.Fatalf("ID-free alias lookup %s: %v %v", query, docs, err)
		}
	}
	var entries, aliases int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_documents WHERE generation=$1`, snapshot.Revision).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM glossary_names WHERE generation=$1 AND kind='slang'`, snapshot.Revision).Scan(&aliases); err != nil {
		t.Fatal(err)
	}
	if entries != 2 || aliases != 2 {
		t.Fatalf("ID-free records or aliases lost during projection: entries=%d aliases=%d", entries, aliases)
	}
}

// Exercise the production dictionary engine over pinned persisted generations,
// not the removed SQL token/vector search. Runtime shares built indexes rather
// than rebuilding on each lookup as this small-fixture test helper does.
func (s *Store) searchDictionary(ctx context.Context, revision, scope, generation, query string, limit int) ([]glossary.Term, error) {
	return s.searchDictionaries(ctx, revision, []string{scope}, generation, query, limit)
}

func (s *Store) searchDictionaries(ctx context.Context, revision string, scopes []string, generation, query string, limit int) ([]glossary.Term, error) {
	public, err := s.DictionaryEntries(ctx, generation)
	if err != nil {
		return nil, err
	}
	pub, err := termbase.New(ctx, public)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT document FROM glossary_documents WHERE generation=$1 AND scope=ANY($2::text[]) ORDER BY scope,document_id`, revision, scopes)
	if err != nil {
		return nil, err
	}
	private := []termbase.Entry{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		var term glossary.Term
		if err := json.Unmarshal(raw, &term); err != nil {
			rows.Close()
			return nil, err
		}
		private = append(private, termbase.Entry{Term: term, Table: "glossary"})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pri, err := termbase.New(ctx, private)
	if err != nil {
		return nil, err
	}
	engine := termbase.Engine{Public: pub, Glossary: pri, Options: termbase.Defaults()}
	return engine.Search(ctx, query, limit)
}
