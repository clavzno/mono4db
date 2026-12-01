package concurrency

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/testutil"
)

// newGID returns a gid no other test uses.
func newGID() string { return testutil.GID("site1") }

// testCtx bounds every database call of a test.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newPools creates a database and returns two pools on it: sut is for the code
// under test, obs is for the test's own queries. Keeping them apart means a
// connection leaked by the code under test fails the test instead of hanging
// the cleanup or starving the observer.
func newPools(t *testing.T) (sut, obs *pgxpool.Pool) {
	t.Helper()
	obs = testutil.NewDB(t)
	return openPool(t, obs, nil), obs
}

// openPool opens another pool on base's database. configure may be nil.
func openPool(t *testing.T, base *pgxpool.Pool, configure func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	cfg := base.Config()
	cfg.MaxConns = 8
	if configure != nil {
		configure(cfg)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() {
			pool.Close()
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Error("pool did not close: a connection was never released")
		}
	})
	return pool
}

// checkReleased fails the test unless every connection of pool is returned.
// pgxpool destroys broken connections in the background, so it polls briefly.
func checkReleased(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for pool.Stat().AcquiredConns() != 0 {
		if time.Now().After(deadline) {
			t.Errorf("%d connection(s) still acquired, want 0", pool.Stat().AcquiredConns())
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// hookTracer runs hook before every query; the context it returns is the one
// pgx uses for that query.
type hookTracer struct {
	hook func(ctx context.Context, sql string) context.Context
}

func (h hookTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return h.hook(ctx, d.SQL)
}

func (hookTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// failingOn is a pool configuration under which the statement with the given
// prefix fails, without harming the connection.
func failingOn(prefix string) func(*pgxpool.Config) {
	return func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = hookTracer{func(ctx context.Context, sql string) context.Context {
			if !strings.HasPrefix(sql, prefix) {
				return ctx
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			return canceled
		}}
	}
}

func begin(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *LocalTx {
	t.Helper()
	tx, err := Begin(ctx, pool)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	t.Cleanup(tx.Rollback) // does nothing if the test already ended it
	return tx
}

func apply(t *testing.T, ctx context.Context, tx *LocalTx, op fragmentation.Op) json.RawMessage {
	t.Helper()
	image, err := tx.Apply(ctx, op)
	if err != nil {
		t.Fatalf("Apply(%s %d): %v", op.Kind, op.StopID, err)
	}
	return image
}

func insertOp(id, rdt int64) fragmentation.Op {
	return fragmentation.Op{Kind: fragmentation.OpInsert, StopID: id,
		Row: &ddbms.Row{StopID: id, RdtID: rdt, StationCode: "ASD"}}
}

func updateOp(id, rdt int64) fragmentation.Op {
	op := insertOp(id, rdt)
	op.Kind = fragmentation.OpUpdate
	return op
}

func deleteOp(id int64) fragmentation.Op {
	return fragmentation.Op{Kind: fragmentation.OpDelete, StopID: id}
}

// seed commits rows with rdt_id = 10 for the given stop ids.
func seed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if _, err := pool.Exec(ctx,
			`INSERT INTO stop (stop_id, rdt_id, station_code) VALUES ($1, 10, 'ASD')`, id); err != nil {
			t.Fatalf("seed stop %d: %v", id, err)
		}
	}
}

// checkRow asserts the committed rdt_id of a stop; want 0 means no row. It
// reads with a short deadline, so a blocked reader fails.
func checkRow(t *testing.T, pool *pgxpool.Pool, id, want int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var got int64
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE((SELECT rdt_id FROM stop WHERE stop_id = $1), 0)`, id).Scan(&got); err != nil {
		t.Fatalf("read stop %d: %v", id, err)
	}
	if got != want {
		t.Errorf("stop %d: rdt_id = %d, want %d (0 = no row)", id, got, want)
	}
}

func checkPrepared(t *testing.T, ctx context.Context, pool *pgxpool.Pool, gid string, want bool) {
	t.Helper()
	got, err := IsPrepared(ctx, pool, gid)
	if err != nil {
		t.Fatalf("IsPrepared(%s): %v", gid, err)
	}
	if got != want {
		t.Errorf("IsPrepared(%s) = %v, want %v", gid, got, want)
	}
}

// prepareOps leaves the operations prepared under a new gid.
func prepareOps(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ops ...fragmentation.Op) string {
	t.Helper()
	tx := begin(t, ctx, pool)
	for _, op := range ops {
		apply(t, ctx, tx, op)
	}
	gid := newGID()
	if err := tx.Prepare(ctx, gid); err != nil {
		t.Fatalf("Prepare(%s): %v", gid, err)
	}
	return gid
}

// waitForLockWaiter returns once some backend of this database waits on a lock.
func waitForLockWaiter(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no backend started waiting for a lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
