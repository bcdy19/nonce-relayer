// Package testenv sets up what the integration tests share. Only test code imports it.
package testenv

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/jackc/pgx/v5"
)

// DatabaseURL returns the test database, or skips the test when none is configured:
//
//	RELAYER_TEST_DATABASE_URL=postgres://relayer:relayer@127.0.0.1:54349/nonce_relayer?sslmode=disable
func DatabaseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("RELAYER_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RELAYER_TEST_DATABASE_URL is not set")
	}
	return url
}

// SchemaURL creates an empty schema that is dropped after the test and returns a URL that uses it.
// Several stores opened with the same URL share the schema, like relayer instances share a database.
func SchemaURL(t *testing.T) string {
	t.Helper()
	url := DatabaseURL(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_%d", rand.Uint64())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(context.Background())
	})
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	return url + sep + "search_path=" + schema
}

// OpenStore opens a migrated store in a fresh schema.
func OpenStore(t *testing.T) *store.Store {
	t.Helper()
	return OpenStoreAt(t, SchemaURL(t))
}

// OpenStoreAt opens and migrates a store on a URL from SchemaURL.
func OpenStoreAt(t *testing.T, url string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}
