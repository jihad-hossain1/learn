package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"example.com/shop/shopapi/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// openDB creates the pool (Lesson 42).
func openDB(ctx context.Context, url string, conns int) (*sql.DB, error) {
	conf, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database address: %w", err)
	}
	conf.RuntimeParams["application_name"] = "shopapi"
	conf.RuntimeParams["statement_timeout"] = "15000" // longer than a request may take
	conf.RuntimeParams["lock_timeout"] = "5000"

	pool := stdlib.OpenDB(*conf)
	pool.SetMaxOpenConns(conns)
	pool.SetMaxIdleConns(conns)
	pool.SetConnMaxIdleTime(5 * time.Minute)
	pool.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("connect to database: %w", err), pool.Close())
	}
	return pool, nil
}

// newMigrator knows the migrations (Lesson 44).
func newMigrator(pool *sql.DB) (*goose.Provider, error) {
	dir, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, pool, dir, goose.WithSessionLocker(locker))
}

// PGStore implements Store and OrderStore with PostgreSQL.
type PGStore struct {
	pool *sql.DB
	q    *db.Queries
}

var (
	_ Store      = (*PGStore)(nil)
	_ OrderStore = (*PGStore)(nil)
)

func NewPGStore(pool *sql.DB) *PGStore { return &PGStore{pool: pool, q: db.New(pool)} }

// inTx runs fn in a transaction (Lesson 43).
func (s *PGStore) inTx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit()
}

// orNil turns a zero value into NULL.
func orNil[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isInvalidText reports text that PostgreSQL can't store: a zero character,
// or bytes that aren't UTF-8.
func isInvalidText(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22021"
}
