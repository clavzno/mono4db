package replication

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
)

// testCtx returns a context that bounds everything a test does.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// unreachablePool returns a pool for a database that refuses connections.
func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(),
		"postgres://nobody:nothing@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatalf("open unreachable pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(testCtx(t), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func queryOne[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := pool.QueryRow(testCtx(t), sql, args...).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return v
}

func seedPosition(t *testing.T, pool *pgxpool.Pool, sources ...config.NodeID) {
	t.Helper()
	for _, s := range sources {
		mustExec(t, pool, "INSERT INTO replication_position (source, last_seq) VALUES ($1, 0)", string(s))
	}
}

func position(t *testing.T, pool *pgxpool.Pool, source config.NodeID) int64 {
	t.Helper()
	return queryOne[int64](t, pool, queryPosition, string(source))
}

func stopCount(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	return queryOne[int64](t, pool, "SELECT count(*) FROM stop")
}

// stopText returns the row as text, or "" if there is no such row.
func stopText(t *testing.T, pool *pgxpool.Pool, id int64) string {
	t.Helper()
	return queryOne[string](t, pool,
		"SELECT coalesce((SELECT s::text FROM stop s WHERE stop_id = $1), '')", id)
}

// image is a row image as to_jsonb(stop.*) produces it.
func image(id, rdt int64, station string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(
		`{"stop_id":%d,"rdt_id":%d,"arrival_time":"2025-05-01T10:30:00","departure_time":"2025-05-01T10:31:00","station_code":%q}`,
		id, rdt, station))
}

func upsert(seq, id, rdt int64, station string) Entry {
	return Entry{Seq: seq, Op: EntryUpsert, StopID: id, Payload: image(id, rdt, station)}
}

// appendLog puts entries, with their own seq values, into a source's log.
func appendLog(t *testing.T, pool *pgxpool.Pool, dest config.NodeID, entries ...Entry) {
	t.Helper()
	for _, e := range entries {
		var payload any
		if e.Payload != nil {
			payload = e.Payload
		}
		mustExec(t, pool,
			"INSERT INTO replication_log (seq, gid, dest, op, stop_id, payload) VALUES ($1, 'site1-1', $2, $3, $4, $5)",
			e.Seq, string(dest), string(e.Op), e.StopID, payload)
	}
}

func logSeqs(t *testing.T, pool *pgxpool.Pool, dest config.NodeID) []int64 {
	t.Helper()
	rows, err := pool.Query(testCtx(t), "SELECT seq FROM replication_log WHERE dest = $1 ORDER BY seq", string(dest))
	if err != nil {
		t.Fatalf("query log: %v", err)
	}
	seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("collect log: %v", err)
	}
	return seqs
}

// eventually fails the test if cond does not become true within d.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// peer starts a fake node and closes it when the test ends.
func peer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// newPuller builds a puller for self whose sources are at the given URLs.
func newPuller(self config.NodeID, pool *pgxpool.Pool, urls map[config.NodeID]string) *Puller {
	return &Puller{Cfg: &config.Config{Self: self, URLs: urls}, Pool: pool}
}
