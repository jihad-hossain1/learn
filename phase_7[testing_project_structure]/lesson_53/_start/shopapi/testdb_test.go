//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

var (
	testServer *sql.DB // for creating and dropping databases
	template   string  // an empty shop that every test gets a copy of
)

// TestMain runs once, around all tests of this package.
func TestMain(m *testing.M) {
	code, err := runTests(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration tests:", err)
		code = 1
	}
	os.Exit(code) // skips defers, so they are in runTests
}

func runTests(m *testing.M) (code int, err error) {
	ctx := context.Background()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		return 1, errors.New("TEST_DATABASE_URL is not set")
	}
	if testServer, err = openDB(ctx, os.Getenv("TEST_DATABASE_URL"), 5); err != nil {
		return 1, err
	}
	defer testServer.Close()

	template = randomName()
	if _, err := testServer.ExecContext(ctx, "CREATE DATABASE "+template); err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, dropDB(template)) }()
	if err := migrateTemplate(ctx); err != nil {
		return 1, err
	}
	return m.Run(), nil
}

// migrateTemplate uses our real migrations, so they are tested, too.
func migrateTemplate(ctx context.Context) error {
	pool, err := openDB(ctx, databaseURL(template), 2)
	if err != nil {
		return err
	}
	defer pool.Close() // nobody may be connected to it while it's copied
	migrator, err := newMigrator(pool)
	if err != nil {
		return err
	}
	_, err = migrator.Up(ctx)
	return err
}

// newDB gives a test its own empty shop database.
func newDB(t testing.TB) *sql.DB {
	t.Helper()
	name := randomName()
	if _, err := testServer.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dropDB(name); err != nil {
			t.Error(err)
		}
	})
	pool, err := openDB(t.Context(), databaseURL(name), 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() }) // runs before dropDB
	return pool
}

// dropDB doesn't use t.Context(): that one has ended when a cleanup runs.
func dropDB(name string) error {
	_, err := testServer.ExecContext(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
	return err
}

func randomName() string { return "test_" + strings.ToLower(rand.Text()) }

// databaseURL is TEST_DATABASE_URL with another database name.
func databaseURL(name string) string {
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		panic(err) // openDB has already accepted it
	}
	u.Path = "/" + name
	return u.String()
}
