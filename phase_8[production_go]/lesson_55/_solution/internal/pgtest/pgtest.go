// Package pgtest gives every test its own PostgreSQL database.
// Only tests may import it.
package pgtest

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
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/postgres"
	"example.com/shop/internal/shop"
)

var (
	testServer *sql.DB // for creating and dropping databases
	template   string  // an empty shop that every test gets a copy of
)

// Main must be called by TestMain of every package that uses DB or Store.
func Main(m *testing.M) {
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
	if testServer, err = postgres.Open(ctx, os.Getenv("TEST_DATABASE_URL"), 5); err != nil {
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
	pool, err := postgres.Open(ctx, databaseURL(template), 2)
	if err != nil {
		return err
	}
	defer pool.Close() // nobody may be connected to it while it's copied
	migrator, err := postgres.NewMigrator(pool)
	if err != nil {
		return err
	}
	_, err = migrator.Up(ctx)
	return err
}

// URL is the address of a new, empty shop database, only for this test.
func URL(t testing.TB) string {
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
	return databaseURL(name)
}

// DB is a connection pool for such a database.
func DB(t testing.TB) *sql.DB {
	t.Helper()
	pool, err := postgres.Open(t.Context(), URL(t), 10)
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
		panic(err) // postgres.Open has already accepted it
	}
	u.Path = "/" + name
	return u.String()
}

// --- a shop for tests ---

var Time = time.Date(2027, 1, 15, 10, 0, 0, 0, time.UTC)

// Store returns a store with the user U-1 and these products.
func Store(t testing.TB, products ...shop.Product) *postgres.Store {
	t.Helper()
	store := postgres.NewStore(DB(t))
	rahim := auth.User{ID: "U-1", Email: "rahim@example.com", Role: auth.RoleUser}
	if err := store.CreateUser(t.Context(), rahim, []byte("x")); err != nil {
		t.Fatal(err)
	}
	for _, p := range products {
		if err := store.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func Product(id, name, category string, price, stock int) shop.Product {
	return shop.Product{ID: id, Name: name, Category: category, Price: price, Stock: stock, CreatedAt: Time}
}

func CheckStock(t *testing.T, store *postgres.Store, id string, want int) {
	t.Helper()
	p, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Stock != want {
		t.Errorf("stock of %s = %d, want %d", id, p.Stock, want)
	}
}
