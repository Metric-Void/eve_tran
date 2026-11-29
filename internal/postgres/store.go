// Package postgres persists immutable scoped glossary and SDE generations.
package postgres

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"eve-tran/internal/glossary"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(736294018)`); err != nil {
		return err
	}
	// Historical migrations still declare vector tables. Retain their schema
	// and cached data without keeping vector clients or search code in the app.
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
			hash := sha256.Sum256(data)
			// The historical tokens column is intentionally empty. Search keys
			// are projected transactionally into glossary_names, not descriptions.
			if _, err := tx.Exec(ctx, `INSERT INTO glossary_documents
				(generation,scope,document_id,document,tokens,content_hash)
				VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
				snapshot.Revision, scope, term.ID, data, []string{},
				hex.EncodeToString(hash[:])); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
