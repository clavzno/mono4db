package concurrency

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// injectionGIDs are gids that would change the SQL text if they got into it.
var injectionGIDs = []string{
	"site1-1'; DROP TABLE stop; --",
	"site1-1' OR '1'='1",
	"'; DROP TABLE stop; --",
	"site1-1'",
	"site1-1''",
	"site1-1;",
	"site1-1\\",
	"site1-1\x00",
	"site1-1\n'; DROP TABLE stop; --",
}

func TestCheckGID(t *testing.T) {
	valid := []string{
		"site1-0",
		"site1-1",
		"site2-42",
		"site3-1042",
		"site3-9223372036854775807",
	}
	for _, gid := range valid {
		t.Run(fmt.Sprintf("valid %q", gid), func(t *testing.T) {
			if err := checkGID(gid); err != nil {
				t.Errorf("checkGID(%q) = %v, want nil", gid, err)
			}
		})
	}

	invalid := append([]string{
		"",
		"site",
		"site1",
		"site1-",
		"site-1",
		"site0-1",
		"site4-1",
		"site12-1",
		"Site1-1",
		"SITE1-1",
		"site1_1",
		"site1--1",
		"site1-1-1",
		"site1-1a",
		"site1-a",
		"site1-1.5",
		" site1-1",
		"site1-1 ",
		"site1-1\n",
		"\nsite1-1",
		"xsite1-1",
		"site1-١", // a non-ASCII digit
	}, injectionGIDs...)
	for _, gid := range invalid {
		t.Run(fmt.Sprintf("invalid %q", gid), func(t *testing.T) {
			err := checkGID(gid)
			if err == nil {
				t.Fatalf("checkGID(%q) = nil, want an error", gid)
			}
			if !strings.Contains(err.Error(), "invalid gid") {
				t.Errorf("error %q does not say the gid is invalid", err)
			}
		})
	}
}

// A bad gid must be refused before the database is touched: with a nil pool,
// reaching the database would panic.
func TestResolveRejectsInvalidGIDBeforeUsingThePool(t *testing.T) {
	funcs := map[string]func(context.Context, *pgxpool.Pool, string) error{
		"CommitPrepared":   CommitPrepared,
		"RollbackPrepared": RollbackPrepared,
	}
	for name, finish := range funcs {
		for _, gid := range append([]string{"", "site4-1"}, injectionGIDs...) {
			t.Run(fmt.Sprintf("%s %q", name, gid), func(t *testing.T) {
				err := finish(context.Background(), nil, gid)
				if err == nil || !strings.Contains(err.Error(), "invalid gid") {
					t.Errorf("%s(%q) = %v, want an invalid gid error", name, gid, err)
				}
			})
		}
	}
}

// An unreachable database must never look like "already resolved": that would
// be an ACK for a decision that was not carried out.
func TestUnreachableDatabaseIsAnError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	defer pool.Close()

	const gid = "site1-1"
	if prepared, err := IsPrepared(ctx, pool, gid); err == nil || prepared {
		t.Errorf("IsPrepared = %v, %v; want false and an error", prepared, err)
	} else if !strings.Contains(err.Error(), gid) {
		t.Errorf("IsPrepared error %q does not name the gid", err)
	}
	if err := CommitPrepared(ctx, pool, gid); err == nil {
		t.Error("CommitPrepared = nil, want an error")
	}
	if err := RollbackPrepared(ctx, pool, gid); err == nil {
		t.Error("RollbackPrepared = nil, want an error")
	}
	if tx, err := Begin(ctx, pool); err == nil {
		tx.Rollback()
		t.Error("Begin = nil error, want an error")
	}
}

func TestReason(t *testing.T) {
	pgErr := func(code, msg string) error { return &pgconn.PgError{Code: code, Message: msg} }
	wrap := func(err error) error {
		return fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", err))
	}

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"missing row", ErrMissingRow, "missing row"},
		{"wrapped missing row", wrap(ErrMissingRow), "missing row"},
		{"joined missing row", errors.Join(errors.New("other"), ErrMissingRow), "missing row"},
		{"lock timeout", pgErr("55P03", "canceling statement due to lock timeout"), "lock timeout"},
		{"wrapped lock timeout", wrap(pgErr("55P03", "x")), "lock timeout"},
		{"deadlock", pgErr("40P01", "deadlock detected"), "deadlock"},
		{"wrapped deadlock", wrap(pgErr("40P01", "x")), "deadlock"},
		{"duplicate key", pgErr("23505", "x"), "duplicate key"},
		{"wrapped duplicate key", wrap(pgErr("23505", "x")), "duplicate key"},
		{"not null", pgErr("23502", "x"), "NOT NULL violation"},
		{"wrapped not null", wrap(pgErr("23502", "x")), "NOT NULL violation"},
		{"other SQLSTATE", pgErr("22P02", "invalid input syntax"), "22P02: invalid input syntax"},
		{"wrapped other SQLSTATE", wrap(pgErr("42704", "no such gid")), "42704: no such gid"},
		{"plain", errors.New("node is catching up"), "node is catching up"},
		{"wrapped plain", wrap(errors.New("boom")), "outer: inner: boom"},
		{"context deadline", context.DeadlineExceeded, context.DeadlineExceeded.Error()},
		{"text that only looks like missing row", errors.New("a missing row"), "a missing row"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Reason(tt.err); got != tt.want {
				t.Errorf("Reason(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
