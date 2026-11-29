// Package postgres persists immutable scoped glossary generations and embeddings.
package postgres

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
	pgxvector "github.com/pgvector/pgvector-go/pgx"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	return OpenWithTimeouts(ctx, dsn, 10*time.Second, 2*time.Minute)
}

func OpenWithTimeouts(ctx context.Context, dsn string, connectTimeout, migrationTimeout time.Duration) (*Store, error) {
	connect, cancelConnect := context.WithTimeout(ctx, connectTimeout)
	bootstrap, err := pgx.Connect(connect, dsn)
	cancelConnect()
	if err != nil {
		return nil, errors.New("database connection failed")
	}
	migration, cancelMigration := context.WithTimeout(ctx, migrationTimeout)
	err = migrate(migration, bootstrap)
	cancelMigration()
	_ = bootstrap.Close(context.Background())
	if err != nil {
		return nil, fmt.Errorf("database migration failed: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid database connection configuration")
	}
	cfg.MaxConns, cfg.MaxConnIdleTime = 4, 5*time.Minute
	cfg.AfterConnect = pgxvector.RegisterTypes
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("could not construct database pool")
	}
	probe, cancelProbe := context.WithTimeout(ctx, connectTimeout)
	defer cancelProbe()
	if err := pool.Ping(probe); err != nil {
		pool.Close()
		return nil, errors.New("database pool is unavailable")
	}
	return &Store{pool}, nil
}

func migrate(ctx context.Context, conn *pgx.Conn) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	// Serialize extension and migration initialization across application instances.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(736294018)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return err
	}
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`,
			file.Name()).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		sql, err := migrations.ReadFile("migrations/" + file.Name())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, file.Name()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Import materializes merged user/shared views. Generations are immutable:
// requests pin the revision before searching and never observe partial imports.
func (s *Store) Import(ctx context.Context, snapshot *glossary.Snapshot, scopes []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(736294019)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO glossary_generations(revision) VALUES ($1) ON CONFLICT DO NOTHING`,
		snapshot.Revision); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, scope := range append([]string{"shared"}, scopes...) {
		if seen[scope] {
			continue
		}
		seen[scope] = true
		for _, term := range snapshot.ForScope(scope) {
			data, err := json.Marshal(term)
			if err != nil {
				return err
			}
			content := term.Context + " " + term.Slang
			languages := make([]string, 0, len(term.Names))
			for lang := range term.Names {
				languages = append(languages, lang)
			}
			sort.Strings(languages)
			for _, lang := range languages {
				content += " " + term.Names[lang]
			}
			hash := sha256.Sum256(data)
			if _, err := tx.Exec(ctx, `INSERT INTO glossary_documents
				(generation,scope,document_id,document,tokens,content_hash)
				VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
				snapshot.Revision, scope, term.ID, data, retrieval.Tokens(content),
				hex.EncodeToString(hash[:])); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) Scoped(generation, scope string) retrieval.Searcher {
	return retrieval.SearchFunc(func(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
		return s.Search(ctx, generation, scope, query, limit, nil)
	})
}

type VectorQuery struct {
	Model  string
	Vector []float32
}

func validateVector(vector []float32) error {
	if len(vector) == 0 || len(vector) > 16000 {
		return errors.New("vector dimensions must be between 1 and 16000")
	}
	var norm float64
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return errors.New("vector contains a nonfinite value")
		}
		norm += float64(value) * float64(value)
	}
	if norm == 0 {
		return errors.New("cosine vectors must have nonzero norm")
	}
	return nil
}

func (s *Store) PutEmbedding(ctx context.Context, generation, scope, id, model string, vector []float32) error {
	if strings.TrimSpace(model) == "" {
		return errors.New("embedding model is required")
	}
	if err := validateVector(vector); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO document_embeddings
		(generation,scope,document_id,model,dimensions,embedding) VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (generation,scope,document_id,model)
		DO UPDATE SET dimensions=EXCLUDED.dimensions,embedding=EXCLUDED.embedding`,
		generation, scope, id, model, len(vector), pgvector.NewVector(vector))
	return err
}

// Search fuses lexical and optional dense results. Exact surface matches are
// boosted as candidates, never used as deterministic text substitutions.
func (s *Store) Search(ctx context.Context, generation, scope, query string, limit int, vector *VectorQuery) ([]glossary.Term, error) {
	if limit < 1 {
		return []glossary.Term{}, nil
	}
	limit = min(limit, 128)
	rows, err := s.pool.Query(ctx, `SELECT document FROM glossary_documents d
		WHERE generation=$1 AND scope=$2 AND tokens && $3::text[]
			AND (NOT EXISTS(SELECT 1 FROM unnest($3::text[]) q WHERE char_length(q)>=2)
				OR EXISTS(SELECT 1 FROM unnest(d.tokens) t WHERE t=ANY($3) AND char_length(t)>=2))
		ORDER BY GREATEST((SELECT COALESCE(max(CASE
			WHEN char_length(n.value)>=2 AND strpos(lower($4::text),lower(n.value))>0 THEN 1000000+char_length(n.value)
			WHEN strpos(n.value,'级')>2 AND strpos(lower($4::text),lower(left(n.value,strpos(n.value,'级')-1)))>0 THEN strpos(n.value,'级')-1
			WHEN strpos(n.value,'舰')>2 AND strpos(lower($4::text),lower(left(n.value,strpos(n.value,'舰')-1)))>0 THEN strpos(n.value,'舰')-1
			ELSE 0 END),0) FROM jsonb_each_text(document->'names') n),
			CASE WHEN char_length(document->>'slang')>=2 AND strpos(lower($4::text),lower(document->>'slang'))>0
				THEN 1000000+char_length(document->>'slang') ELSE 0 END) DESC,
			cardinality(ARRAY(SELECT token FROM (SELECT unnest(d.tokens) INTERSECT SELECT unnest($3::text[])) matched(token) WHERE char_length(token)>=2)) DESC,
			char_length((document->'names')::text),document_id LIMIT $5`,
		generation, scope, retrieval.Tokens(query), query, limit)
	if err != nil {
		return nil, err
	}
	lexical, err := scanTerms(rows)
	if err != nil {
		return nil, err
	}
	lists := [][]glossary.Term{lexical}
	if vector != nil {
		if err := validateVector(vector.Vector); err != nil || vector.Model == "" {
			return nil, errors.New("invalid query embedding")
		}
		rows, err := s.pool.Query(ctx, `WITH filtered AS MATERIALIZED (
			SELECT document_id,embedding FROM document_embeddings
			WHERE generation=$1 AND scope=$2 AND model=$3 AND dimensions=$4
		)
		SELECT d.document FROM filtered e JOIN glossary_documents d
			ON d.generation=$1 AND d.scope=$2 AND d.document_id=e.document_id
		ORDER BY e.embedding <=> $5, d.document_id LIMIT $6`,
			generation, scope, vector.Model, len(vector.Vector), pgvector.NewVector(vector.Vector), limit)
		if err != nil {
			return nil, err
		}
		dense, err := scanTerms(rows)
		if err != nil {
			return nil, err
		}
		lists = append(lists, dense)
	}
	return retrieval.FuseContext(ctx, query, limit, lists...), nil
}

func scanTerms(rows pgx.Rows) ([]glossary.Term, error) {
	defer rows.Close()
	terms := []glossary.Term{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var term glossary.Term
		if err := json.Unmarshal(data, &term); err != nil {
			return nil, err
		}
		terms = append(terms, term)
	}
	return terms, rows.Err()
}
