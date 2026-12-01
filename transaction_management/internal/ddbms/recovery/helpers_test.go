package recovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/twopc"
)

// waitTimeout bounds every wait for something that should happen promptly.
const waitTimeout = 5 * time.Second

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

// closedURL returns a URL that refuses connections.
func closedURL() string {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	return s.URL
}

// prepare leaves a prepared transaction named gid that inserts stopID.
func prepare(t *testing.T, pool *pgxpool.Pool, gid string, stopID int64) {
	t.Helper()
	ctx := testCtx(t)
	tx, err := concurrency.Begin(ctx, pool)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := tx.Exec(ctx, `INSERT INTO stop (stop_id, rdt_id, station_code) VALUES ($1, 1, 'X')`, stopID); err != nil {
		tx.Rollback()
		t.Fatalf("insert: %v", err)
	}
	if err := tx.Prepare(ctx, gid); err != nil {
		t.Fatalf("prepare %s: %v", gid, err)
	}
}

// outcome reports what became of a transaction made by prepare: "prepared",
// "committed" or "rolled back".
func outcome(t *testing.T, pool *pgxpool.Pool, gid string, stopID int64) string {
	t.Helper()
	ctx := testCtx(t)
	prepared, err := concurrency.IsPrepared(ctx, pool, gid)
	if err != nil {
		t.Fatalf("is prepared: %v", err)
	}
	if prepared {
		return "prepared"
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stop WHERE stop_id = $1)`, stopID).Scan(&exists); err != nil {
		t.Fatalf("read stop: %v", err)
	}
	if exists {
		return "committed"
	}
	return "rolled back"
}

func logEntry(t *testing.T, pool *pgxpool.Pool, gid string, state twopc.State, participants ...config.NodeID) {
	t.Helper()
	ids := make([]string, len(participants))
	for i, id := range participants {
		ids[i] = string(id)
	}
	if _, err := pool.Exec(testCtx(t),
		`INSERT INTO twopc_log (gid, participants, state) VALUES ($1, $2, $3)`,
		gid, ids, string(state)); err != nil {
		t.Fatalf("insert twopc_log %s: %v", gid, err)
	}
}

// readState returns gid's logged state. It is safe to call from any goroutine.
func readState(pool *pgxpool.Pool, gid string) (twopc.State, error) {
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var s twopc.State
	err := pool.QueryRow(ctx, `SELECT state FROM twopc_log WHERE gid = $1`, gid).Scan(&s)
	return s, err
}

// eventually polls cond until it is true or timeout passes.
func eventually(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
