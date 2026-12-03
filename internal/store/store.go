// Package store keeps the relayer state in Postgres: signers and their leases, requests, nonce slots,
// the signed attempts for each slot, and the slot timeline.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrWrongChain means the database was set up for another chain.
var ErrWrongChain = errors.New("database belongs to another chain")

type Store struct {
	db *pgxpool.Pool
}

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() { s.db.Close() }

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

// migrationLock is the advisory lock key held while migrating (any constant works; this is "nonce-rl").
const migrationLock = 0x6e6f6e63652d726c

// Migrate applies the embedded migrations that have not run yet, each in its own transaction.
// Instances starting together take turns: the first one migrates and the others find nothing to do.
func (s *Store) Migrate(ctx context.Context) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(migrationLock)); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, int64(migrationLock)) }()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, file := range files {
		var done bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, file).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		body, err := migrations.ReadFile(file)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, file)
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", file, err)
		}
	}
	return nil
}

// BindChain records the chain on first start and afterwards checks that it has not changed.
func (s *Store) BindChain(ctx context.Context, chainID uint64) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO network (chain_id) VALUES ($1) ON CONFLICT DO NOTHING`, int64(chainID)); err != nil {
		return err
	}
	var bound int64
	if err := s.db.QueryRow(ctx, `SELECT chain_id FROM network`).Scan(&bound); err != nil {
		return err
	}
	if uint64(bound) != chainID {
		return fmt.Errorf("%w: database is for chain %d, RPC is chain %d", ErrWrongChain, bound, chainID)
	}
	return nil
}
