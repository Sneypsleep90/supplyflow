//go:build integration

package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"supplyflow/internal/postgres/db"
)

func TestPostgresConnection(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is required; use a separate test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pool, err := Open(ctx, url, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.New(pool).CheckConnection(ctx); err != nil {
		t.Fatal(err)
	}
}
