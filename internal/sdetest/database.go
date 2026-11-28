package sdetest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DatabaseURL creates an isolated schema in the Compose test database.
func DatabaseURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("EVE_TRAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run with Docker Compose to exercise SDE runtime integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("could not connect to the Compose test database")
	}
	schema := pgx.Identifier{"test_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := root.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = root.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = root.Close(ctx)
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	query := u.Query()
	query.Set("search_path", schema+",public")
	u.RawQuery = query.Encode()
	return u.String()
}
