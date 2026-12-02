// Package testutil holds helpers shared by the DB-backed tests.
package testutil

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewDB creates a fresh database on the server named by TEST_DB_URL, applies
// db/schema.sql and returns a pool for it. Each call stands for one node's
// database. The database is dropped when the test ends. It skips the test if
// TEST_DB_URL is unset.
//
// Prepared transaction ids are global to a PostgreSQL server, so gid_seq starts
// at a random value. Tests that make up their own gids must make them unique too
// (see GID).
func NewDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		t.Skip("set TEST_DB_URL to a disposable PostgreSQL server (max_prepared_transactions > 0) to run DB tests")
	}
	ctx := context.Background()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to TEST_DB_URL: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })

	name := fmt.Sprintf("test_%d", rand.Int64())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Logf("drop database %s: %v", name, err)
		}
	})

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse TEST_DB_URL: %v", err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() {
		rows, err := pool.Query(ctx, "SELECT gid FROM pg_prepared_xacts WHERE database = current_database()")
		if err == nil {
			gids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			for _, gid := range gids {
				if _, err := pool.Exec(ctx, "ROLLBACK PREPARED '"+gid+"'"); err != nil {
					t.Logf("rollback prepared %s: %v", gid, err)
				}
			}
		}
		pool.Close()
	})

	_, file, _, _ := runtime.Caller(0)
	schema, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "db", "schema.sql"))
	if err != nil {
		t.Fatalf("read schema.sql: %v", err)
	}
	if _, err := pool.Exec(ctx, string(schema)); err != nil {
		t.Fatalf("apply schema.sql: %v", err)
	}
	if _, err := pool.Exec(ctx, "SELECT setval('gid_seq', $1)", 1+rand.Int64N(1<<50)); err != nil {
		t.Fatalf("seed gid_seq: %v", err)
	}
	return pool
}

// GID returns a gid for site (such as "site1") that no other test will use.
func GID(site string) string {
	return fmt.Sprintf("%s-%d", site, rand.Int64N(1<<62))
}
