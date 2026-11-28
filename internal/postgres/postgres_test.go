package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestOpenDoesNotDiscloseInvalidConnectionString(t *testing.T) {
	t.Parallel()
	pool, err := Open(t.Context(), "postgres://user:do-not-log@localhost:bad/db", time.Second)
	if pool != nil || err == nil {
		t.Fatal("expected invalid configuration to fail without a pool")
	}
	if strings.Contains(err.Error(), "do-not-log") {
		t.Fatal("error disclosed the database password")
	}
}

func TestOpenHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pool, err := Open(ctx, "postgres://user:example@127.0.0.1:1/db?sslmode=disable", time.Second)
	if pool != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled connection attempt without a pool, got %v", err)
	}
}
