// Package db opens the Postgres pool, runs migrations and guards single-instance use.
package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	migrations "github.com/dusansimic/wabkp/backend/db"
)

// NewPool opens a pgx pool and checks the connection.
func NewPool(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Migrate applies all pending goose migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
	sub, err := fs.Sub(migrations.Migrations, "migrations")
	if err != nil {
		return fmt.Errorf("migrations fs: %w", err)
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sub)
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}
	results, err := provider.Up(ctx)
	for _, r := range results {
		log.Info("migration applied", "version", r.Source.Version, "file", r.Source.Path, "duration", r.Duration)
	}
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// lockKey is the advisory lock key. It is the ASCII bytes of "wabkp".
const lockKey int64 = 0x7761626b70

// ErrLocked means another wabkp instance already holds the lock.
var ErrLocked = errors.New("another wabkp instance uses this database")

// Lock holds a session-level Postgres advisory lock on a dedicated connection.
// The server frees the lock when Release is called or the process exits.
type Lock struct {
	conn *pgx.Conn
}

// AcquireLock takes the advisory lock. It returns ErrLocked if another instance holds it.
func AcquireLock(ctx context.Context, url string) (*Lock, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("connect for advisory lock: %w", err)
	}
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&ok); err != nil {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("take advisory lock: %w", err)
	}
	if !ok {
		_ = conn.Close(ctx)
		return nil, ErrLocked
	}
	return &Lock{conn: conn}, nil
}

// Held reports whether this process still holds the lock. It asks the server,
// so it also notices a lost connection.
func (l *Lock) Held(ctx context.Context) bool {
	if l == nil || l.conn == nil {
		return false
	}
	var held bool
	// An advisory lock with a bigint key is stored as classid (high 32 bits),
	// objid (low 32 bits) and objsubid 1.
	err := l.conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND granted AND objsubid = 1
			  AND pid = pg_backend_pid()
			  AND classid::bigint = $1 AND objid::bigint = $2)`,
		lockKey>>32, lockKey&0xffffffff).Scan(&held)
	return err == nil && held
}

// Release closes the lock connection. This frees the lock.
func (l *Lock) Release(ctx context.Context) {
	if l.conn == nil {
		return
	}
	_ = l.conn.Close(ctx)
	l.conn = nil
}
