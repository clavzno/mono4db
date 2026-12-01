package concurrency

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
)

func TestBeginSettings(t *testing.T) {
	_, obs := newPools(t)
	ctx := testCtx(t)

	// A stricter database default must not leak into local transactions.
	var name string
	if err := obs.QueryRow(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.Exec(ctx, `ALTER DATABASE `+name+` SET default_transaction_isolation = 'serializable'`); err != nil {
		t.Fatal(err)
	}
	// One connection, so the check after the transaction sees the same session.
	pool := openPool(t, obs, func(c *pgxpool.Config) { c.MaxConns = 1 })

	tx := begin(t, ctx, pool)
	var isolation, timeout string
	if err := tx.conn.QueryRow(ctx,
		`SELECT current_setting('transaction_isolation'), current_setting('lock_timeout')`).
		Scan(&isolation, &timeout); err != nil {
		t.Fatal(err)
	}
	if isolation != "read committed" {
		t.Errorf("isolation = %q, want read committed", isolation)
	}
	if timeout != "5s" || LockTimeout != "5s" {
		t.Errorf("lock_timeout = %q, LockTimeout = %q, want 5s", timeout, LockTimeout)
	}
	tx.Rollback()

	if err := pool.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "0" {
		t.Errorf("lock_timeout after the transaction = %q, want 0 (SET LOCAL)", timeout)
	}
}

func TestBeginReleasesTheConnectionOnFailure(t *testing.T) {
	_, obs := newPools(t)

	for name, statement := range map[string]string{
		"BEGIN fails":            "BEGIN",
		"SET lock_timeout fails": "SET LOCAL lock_timeout",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testCtx(t)
			pool := openPool(t, obs, func(c *pgxpool.Config) {
				c.MaxConns = 1
				failingOn(statement)(c)
			})
			tx, err := Begin(ctx, pool)
			if err == nil {
				tx.Rollback()
				t.Fatal("Begin succeeded, want an error")
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error %v does not wrap the cause", err)
			}
			checkReleased(t, pool)

			// The connection must not be left inside a transaction.
			var a, b time.Time
			if err := pool.QueryRow(ctx, `SELECT now()`).Scan(&a); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)
			if err := pool.QueryRow(ctx, `SELECT now()`).Scan(&b); err != nil {
				t.Fatal(err)
			}
			if a.Equal(b) {
				t.Error("connection was returned to the pool with a transaction open")
			}
		})
	}

	t.Run("pool exhausted until the context ends", func(t *testing.T) {
		pool := openPool(t, obs, func(c *pgxpool.Config) { c.MaxConns = 1 })
		first := begin(t, testCtx(t), pool)

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if tx, err := Begin(ctx, pool); !errors.Is(err, context.DeadlineExceeded) {
			if tx != nil {
				tx.Rollback()
			}
			t.Errorf("Begin = %v, want deadline exceeded", err)
		}
		first.Rollback()
		checkReleased(t, pool)
	})
}

// decodeImage parses the JSON of one row as Apply returns it.
func decodeImage(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("image %s is not a JSON object: %v", raw, err)
	}
	return m
}

func TestApplyImages(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)

	arrival := time.Date(2025, 11, 1, 8, 30, 0, 0, time.UTC)
	departure := arrival.Add(2 * time.Minute)
	const id = int64(7)
	inserted := &ddbms.Row{StopID: id, RdtID: 100, ArrivalTime: &arrival, StationCode: "ASD"}
	updated := &ddbms.Row{StopID: id, RdtID: 200, DepartureTime: &departure, StationCode: "ut'; --"}

	afterInsert := map[string]any{"stop_id": 7.0, "rdt_id": 100.0,
		"arrival_time": "2025-11-01T08:30:00", "departure_time": nil, "station_code": "ASD"}
	afterUpdate := map[string]any{"stop_id": 7.0, "rdt_id": 200.0,
		"arrival_time": nil, "departure_time": "2025-11-01T08:32:00", "station_code": "ut'; --"}

	steps := []struct {
		name    string
		op      fragmentation.Op
		want    map[string]any
		wantRdt int64 // committed afterwards; 0 = no row
	}{
		{"insert", fragmentation.Op{Kind: fragmentation.OpInsert, StopID: id, Row: inserted}, afterInsert, 100},
		{"update", fragmentation.Op{Kind: fragmentation.OpUpdate, StopID: id, Row: updated}, afterUpdate, 200},
		{"delete returns the removed row", deleteOp(id), afterUpdate, 0},
	}
	before := int64(0)
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			tx := begin(t, ctx, sut)
			got := decodeImage(t, apply(t, ctx, tx, s.op))
			if !reflect.DeepEqual(got, s.want) {
				t.Errorf("image = %v, want %v", got, s.want)
			}
			checkRow(t, obs, id, before) // not visible yet

			gid := prepareGID(t, ctx, tx)
			if err := CommitPrepared(ctx, sut, gid); err != nil {
				t.Fatalf("CommitPrepared: %v", err)
			}
			checkRow(t, obs, id, s.wantRdt)
			checkReleased(t, sut)
		})
		before = s.wantRdt
	}
}

func TestApplyErrors(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1)

	tests := []struct {
		name       string
		op         fragmentation.Op
		missing    bool
		wantReason string // checked when not empty
	}{
		{"update of a missing row", updateOp(99, 1), true, "missing row"},
		{"delete of a missing row", deleteOp(99), true, "missing row"},
		{"insert of a duplicate key", insertOp(1, 5), false, "duplicate key"},
		{"insert without a row", fragmentation.Op{Kind: fragmentation.OpInsert, StopID: 2}, false, ""},
		{"update without a row", fragmentation.Op{Kind: fragmentation.OpUpdate, StopID: 1}, false, ""},
		{"unknown kind", fragmentation.Op{Kind: "upsert", StopID: 1, Row: insertOp(1, 5).Row}, false, ""},
		{"empty kind", fragmentation.Op{StopID: 1}, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := begin(t, ctx, sut)
			image, err := tx.Apply(ctx, tt.op)
			if err == nil {
				t.Fatalf("Apply = %s, want an error", image)
			}
			if image != nil {
				t.Errorf("image = %s, want nil with an error", image)
			}
			if got := errors.Is(err, ErrMissingRow); got != tt.missing {
				t.Errorf("errors.Is(%v, ErrMissingRow) = %v, want %v", err, got, tt.missing)
			}
			if tt.wantReason != "" && Reason(err) != tt.wantReason {
				t.Errorf("Reason = %q, want %q", Reason(err), tt.wantReason)
			}
			tx.Rollback()
			checkReleased(t, sut)
			checkRow(t, obs, 1, 10)
			checkRow(t, obs, 2, 0)
		})
	}

	t.Run("canceled context", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := tx.Apply(canceled, updateOp(1, 5)); !errors.Is(err, context.Canceled) {
			t.Errorf("Apply = %v, want context canceled", err)
		}
		tx.Rollback()
		checkReleased(t, sut)
		checkRow(t, obs, 1, 10)
	})
}

// Exec, including a real NOT NULL violation and a real unmapped SQLSTATE.
func TestExec(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)

	t.Run("runs inside the transaction", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		if err := tx.Exec(ctx,
			`INSERT INTO stop (stop_id, rdt_id, station_code) VALUES ($1, $2, 'ASD')`, 1, 10); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		checkRow(t, obs, 1, 0)
		tx.Rollback()
		checkRow(t, obs, 1, 0)
		checkReleased(t, sut)
	})

	for name, tt := range map[string]struct{ sql, want string }{
		"NOT NULL": {`INSERT INTO stop (stop_id, rdt_id, station_code) VALUES (2, NULL, 'ASD')`,
			"NOT NULL violation"},
		"other SQLSTATE": {`SELECT 1/0`, "22012: division by zero"},
	} {
		t.Run(name, func(t *testing.T) {
			tx := begin(t, ctx, sut)
			err := tx.Exec(ctx, tt.sql)
			if err == nil {
				t.Fatal("Exec succeeded, want an error")
			}
			if got := Reason(err); got != tt.want {
				t.Errorf("Reason = %q, want %q", got, tt.want)
			}
			tx.Rollback()
			checkReleased(t, sut)
		})
	}
}

func TestRollback(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1)

	t.Run("discards changes and is safe twice", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		apply(t, ctx, tx, updateOp(1, 99))
		tx.Rollback()
		checkReleased(t, sut)
		tx.Rollback()
		checkReleased(t, sut)
		checkRow(t, obs, 1, 10)

		// The row lock is gone.
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := obs.Exec(short, `UPDATE stop SET rdt_id = 10 WHERE stop_id = 1`); err != nil {
			t.Errorf("row still locked after Rollback: %v", err)
		}
	})

	t.Run("after Prepare keeps the prepared transaction", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		apply(t, ctx, tx, updateOp(1, 99))
		gid := prepareGID(t, ctx, tx)
		tx.Rollback()
		tx.Rollback()
		checkPrepared(t, ctx, obs, gid, true)
		checkReleased(t, sut)
		if err := RollbackPrepared(ctx, sut, gid); err != nil {
			t.Fatal(err)
		}
	})
}

func prepareGID(t *testing.T, ctx context.Context, tx *LocalTx) string {
	t.Helper()
	gid := newGID()
	if err := tx.Prepare(ctx, gid); err != nil {
		t.Fatalf("Prepare(%s): %v", gid, err)
	}
	return gid
}

// Repeated use of a one-connection pool hangs (and fails) on any leak.
func TestConnectionsAreReused(t *testing.T) {
	_, obs := newPools(t)
	ctx := testCtx(t)
	pool := openPool(t, obs, func(c *pgxpool.Config) { c.MaxConns = 1 })

	for i := range int64(5) {
		tx := begin(t, ctx, pool)
		apply(t, ctx, tx, insertOp(i+1, 10))
		gid := prepareGID(t, ctx, tx)
		if err := CommitPrepared(ctx, pool, gid); err != nil {
			t.Fatalf("CommitPrepared: %v", err)
		}

		tx = begin(t, ctx, pool)
		if _, err := tx.Apply(ctx, insertOp(i+1, 10)); err == nil {
			t.Fatal("duplicate insert succeeded")
		}
		tx.Rollback()

		tx = begin(t, ctx, pool)
		if err := tx.Prepare(ctx, "bad gid"); err == nil {
			t.Fatal("Prepare accepted a bad gid")
		}
	}
	checkReleased(t, pool)
	if got := pool.Stat().NewConnsCount(); got != 1 {
		t.Errorf("pool opened %d connections, want 1: healthy ones should be reused", got)
	}
}
