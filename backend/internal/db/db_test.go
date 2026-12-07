package db

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dusansimic/wabkp/backend/internal/testenv"
)

// testDB creates a fresh database on the dev Postgres and returns its URL.
// The test is skipped if WABKP_DATABASE_URL is not set.
func testDB(t *testing.T) string {
	t.Helper()
	base := os.Getenv("WABKP_DATABASE_URL")
	if base == "" {
		testenv.Missing(t, "WABKP_DATABASE_URL is not set (run through mise)")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })

	name := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestMigrateCreatesSchemas(t *testing.T) {
	ctx := context.Background()
	url := testDB(t)
	pool, err := NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	log := slog.New(slog.DiscardHandler)
	// Running twice must be safe.
	for range 2 {
		if err := Migrate(ctx, pool, log); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err = pool.QueryRow(ctx,
		"SELECT count(*) FROM information_schema.schemata WHERE schema_name IN ('app','whatsmeow')").Scan(&n)
	if err != nil || n != 2 {
		t.Fatalf("schemas: n=%d err=%v", n, err)
	}
}

func TestAdvisoryLockIsExclusive(t *testing.T) {
	ctx := context.Background()
	url := testDB(t)

	first, err := AcquireLock(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Held(ctx) {
		t.Fatal("lock is not reported as held")
	}
	if _, err := AcquireLock(ctx, url); !errors.Is(err, ErrLocked) {
		t.Fatalf("want ErrLocked, got %v", err)
	}
	first.Release(ctx)
	if first.Held(ctx) {
		t.Fatal("released lock is reported as held")
	}

	second, err := AcquireLock(ctx, url)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	second.Release(ctx)
}
