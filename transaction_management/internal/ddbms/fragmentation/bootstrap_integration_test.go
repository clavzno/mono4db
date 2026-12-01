package fragmentation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/testutil"
)

// openIsolatedSchema creates a dedicated PostgreSQL schema in TEST_DB_URL,
// applies db/schema.sql inside it, and returns a pool whose search_path is
// pinned to that schema. The schema is dropped on test cleanup.
func openIsolatedSchema(t *testing.T, suffix string) *pgxpool.Pool {
	t.Helper()

	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		t.Skip("set TEST_DB_URL (e.g. postgres://app:app_password@localhost:5441/appdb) to run DB integration tests")
	}

	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin pool: %v", err)
	}

	schemaName := fmt.Sprintf("test_frag_%d_%s", time.Now().UnixNano(), suffix)
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+schemaName); err != nil {
		adminPool.Close()
		t.Fatalf("create schema %s: %v", schemaName, err)
	}

	schemaPath := filepath.Join("..", "..", "..", "db", "schema.sql")
	schemaSQL, err := os.ReadFile(schemaPath)
	if err != nil {
		adminPool.Close()
		t.Fatalf("read schema.sql: %v", err)
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		adminPool.Close()
		t.Fatalf("parse TEST_DB_URL: %v", err)
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schemaName

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		adminPool.Close()
		t.Fatalf("open schema pool: %v", err)
	}

	if _, err := pool.Exec(ctx, string(schemaSQL)); err != nil {
		pool.Close()
		adminPool.Close()
		t.Fatalf("apply schema.sql: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		_, _ = adminPool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE")
		adminPool.Close()
	})

	return pool
}

func TestIntegrationComputeSplit(t *testing.T) {
	ctx := context.Background()

	t.Run("empty stop table wraps pgx.ErrNoRows", func(t *testing.T) {
		pool := openIsolatedSchema(t, "empty")
		_, _, err := ComputeSplit(ctx, pool)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want wrapping pgx.ErrNoRows", err)
		}
	})

	t.Run("weighted median and id_base multiple of 3", func(t *testing.T) {
		pool := openIsolatedSchema(t, "weighted")
		// Station row counts (byte order): A=1, B=4, C=1 (total=6, half=3).
		// rows_before: A=0 (|0-3|=3), B=1 (|1-3|=2), C=5 (|5-3|=2) -> wait, use asymmetric counts:
		// A=1, B=3, C=2 (total=6, half=3):
		// rows_before: A=0 (dist 3), B=1 (dist 2), C=4 (dist 1) => unique winner C.
		rows := []ddbms.Row{
			{StopID: 1, RdtID: 10, StationCode: "A"},
			{StopID: 2, RdtID: 10, StationCode: "B"},
			{StopID: 3, RdtID: 10, StationCode: "B"},
			{StopID: 4, RdtID: 10, StationCode: "B"},
			{StopID: 5, RdtID: 10, StationCode: "C"},
			{StopID: 9, RdtID: 10, StationCode: "C"}, // max(stop_id) = 9 (exact multiple of 3 -> id_base = 12)
		}
		if err := InsertRowsToSelf(ctx, pool, rows); err != nil {
			t.Fatalf("seed rows: %v", err)
		}

		s0, idBase, err := ComputeSplit(ctx, pool)
		if err != nil {
			t.Fatalf("ComputeSplit failed: %v", err)
		}
		if *s0 != "C" {
			t.Errorf("s0 = %q, want %q", *s0, "C")
		}
		if *idBase != 12 {
			t.Errorf("idBase = %d, want 12", *idBase)
		}
	})

	t.Run("tie-breaking picks smaller station_code in byte order", func(t *testing.T) {
		pool := openIsolatedSchema(t, "tiebreak")
		// A=1, B=2, C=1 (total=4, half=2):
		// rows_before: A=0 (dist 2), B=1 (dist 1), C=3 (dist 1).
		// B and C tie at distance 1; byte-order tiebreaker must pick B.
		rows := []ddbms.Row{
			{StopID: 1, RdtID: 10, StationCode: "C"},
			{StopID: 2, RdtID: 10, StationCode: "B"},
			{StopID: 3, RdtID: 10, StationCode: "B"},
			{StopID: 4, RdtID: 10, StationCode: "A"},
		}
		if err := InsertRowsToSelf(ctx, pool, rows); err != nil {
			t.Fatalf("seed rows: %v", err)
		}

		s0, _, err := ComputeSplit(ctx, pool)
		if err != nil {
			t.Fatalf("ComputeSplit failed: %v", err)
		}
		if *s0 != "B" {
			t.Errorf("s0 = %q, want %q", *s0, "B")
		}
	})
}

func TestIntegrationMetadataAndIdempotency(t *testing.T) {
	ctx := context.Background()
	pool := openIsolatedSchema(t, "meta")

	// Before bootstrap, LoadMetadata returns zero-value Metadata.
	before, err := LoadMetadata(ctx, pool)
	if err != nil {
		t.Fatalf("LoadMetadata before bootstrap: %v", err)
	}
	if before.IsBootstrapped || before.S0 != "" || before.IDBase != 0 {
		t.Fatalf("before = %+v, want zero Metadata", before)
	}

	// Apply initial metadata on LeafA.
	initial := Metadata{S0: "LEDN", IDBase: 30, IsBootstrapped: false}
	if err := ApplyMetadata(ctx, pool, config.LeafA, initial); err != nil {
		t.Fatalf("ApplyMetadata(initial): %v", err)
	}

	// Simulate replication progress already made; re-applying metadata must not reset it.
	if _, err := pool.Exec(ctx, "UPDATE replication_position SET last_seq = 42 WHERE source = $1", string(config.Central)); err != nil {
		t.Fatalf("update replication_position: %v", err)
	}

	final := Metadata{S0: "LEDN", IDBase: 30, IsBootstrapped: true}
	if err := ApplyMetadata(ctx, pool, config.LeafA, final); err != nil {
		t.Fatalf("ApplyMetadata(final): %v", err)
	}

	got, err := LoadMetadata(ctx, pool)
	if err != nil {
		t.Fatalf("LoadMetadata after bootstrap: %v", err)
	}
	if *got != final {
		t.Errorf("LoadMetadata = %+v, want %+v", *got, final)
	}

	// Verify stop_id_seq generates id_base + 2 = 32, then 35.
	var firstID, secondID int64
	if err := pool.QueryRow(ctx, "SELECT nextval('stop_id_seq'), nextval('stop_id_seq')").Scan(&firstID, &secondID); err != nil {
		t.Fatalf("nextval(stop_id_seq): %v", err)
	}
	if firstID != 32 || secondID != 35 {
		t.Errorf("sequence values = (%d, %d), want (32, 35)", firstID, secondID)
	}

	// Verify replication_position was preserved.
	var lastSeq int64
	if err := pool.QueryRow(ctx, "SELECT last_seq FROM replication_position WHERE source = $1", string(config.Central)).Scan(&lastSeq); err != nil {
		t.Fatalf("query replication_position: %v", err)
	}
	if lastSeq != 42 {
		t.Errorf("last_seq = %d, want 42 (must not be reset on re-apply)", lastSeq)
	}
}

func TestIntegrationBootstrapEndToEndAndConsistency(t *testing.T) {
	ctx := context.Background()

	poolC := openIsolatedSchema(t, "c")
	poolA := openIsolatedSchema(t, "a")
	poolB := openIsolatedSchema(t, "b")

	t1 := time.Date(2025, 1, 15, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2025, 1, 15, 8, 5, 0, 0, time.UTC)

	seed := []ddbms.Row{
		{StopID: 1, RdtID: 100, ArrivalTime: &t1, DepartureTime: &t2, StationCode: "ASD"},
		{StopID: 2, RdtID: 100, ArrivalTime: nil, DepartureTime: &t2, StationCode: "ASD"},
		{StopID: 3, RdtID: 101, ArrivalTime: &t1, DepartureTime: nil, StationCode: "GVC"},
		{StopID: 4, RdtID: 102, ArrivalTime: &t1, DepartureTime: &t2, StationCode: "LEDN"},
		{StopID: 5, RdtID: 102, ArrivalTime: nil, DepartureTime: nil, StationCode: "RTD"},
		{StopID: 6, RdtID: 103, ArrivalTime: &t1, DepartureTime: &t2, StationCode: "UT"},
		{StopID: 7, RdtID: 104, ArrivalTime: &t1, DepartureTime: &t2, StationCode: "ZL"},
	}
	if err := InsertRowsToSelf(ctx, poolC, seed); err != nil {
		t.Fatalf("seed C: %v", err)
	}

	newLeafServer := func(id config.NodeID, pool *pgxpool.Pool) *httptest.Server {
		cfg := &config.Config{Self: id}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /internal/bootstrap/meta", HandleBootstrapMeta(cfg, pool))
		mux.HandleFunc("POST /internal/bootstrap/rows", HandleBootstrapRows(pool))
		return httptest.NewServer(mux)
	}

	srvA := newLeafServer(config.LeafA, poolA)
	defer srvA.Close()
	srvB := newLeafServer(config.LeafB, poolB)
	defer srvB.Close()

	cfgC := &config.Config{
		Self: config.Central,
		URLs: map[config.NodeID]string{
			config.Central: "http://unused",
			config.LeafA:   srvA.URL,
			config.LeafB:   srvB.URL,
		},
	}

	res, err := Bootstrap(ctx, cfgC, poolC)
	if err != nil {
		t.Fatalf("Bootstrap failed: %v", err)
	}
	if res.RowsA+res.RowsB != int64(len(seed)) {
		t.Fatalf("RowsA(%d) + RowsB(%d) != %d", res.RowsA, res.RowsB, len(seed))
	}

	// Re-running Bootstrap on an already-bootstrapped cluster must return early
	// without contacting leaves (and without flipping bootstrapped to false).
	srvA.Close()
	srvB.Close()
	res2, err := Bootstrap(ctx, cfgC, poolC)
	if err != nil {
		t.Fatalf("second Bootstrap failed: %v", err)
	}
	if res2 != res {
		t.Errorf("second Bootstrap result = %+v, want %+v", res2, res)
	}

	// Verify docs/ddbms.md MD5 consistency check between C and each leaf.
	checkFragment := func(name string, leafPool *pgxpool.Pool, op string) {
		t.Helper()
		q := fmt.Sprintf(`
			SELECT count(*), COALESCE(md5(string_agg(f::text, ',' ORDER BY stop_id)), '')
			FROM stop f
			WHERE station_code COLLATE "C" %s $1
		`, op)

		var cCount, lCount int64
		var cHash, lHash string
		if err := poolC.QueryRow(ctx, q, res.S0).Scan(&cCount, &cHash); err != nil {
			t.Fatalf("query C %s: %v", name, err)
		}
		if err := leafPool.QueryRow(ctx, `
			SELECT count(*), COALESCE(md5(string_agg(f::text, ',' ORDER BY stop_id)), '')
			FROM stop f
		`).Scan(&lCount, &lHash); err != nil {
			t.Fatalf("query %s: %v", name, err)
		}
		if cCount != lCount || cHash != lHash {
			t.Errorf("%s mismatch: C=(%d, %s) vs leaf=(%d, %s)", name, cCount, cHash, lCount, lHash)
		}
	}

	checkFragment("LeafA", poolA, "<")
	checkFragment("LeafB", poolB, ">=")

	// Verify all three nodes are marked bootstrapped and have disjoint stop_id_seq residues.
	pools := map[config.NodeID]*pgxpool.Pool{
		config.Central: poolC,
		config.LeafA:   poolA,
		config.LeafB:   poolB,
	}
	seenIDs := make(map[int64]config.NodeID)
	for id, p := range pools {
		meta, err := LoadMetadata(ctx, p)
		if err != nil {
			t.Fatalf("LoadMetadata(%s): %v", id, err)
		}
		if !meta.IsBootstrapped || meta.S0 != res.S0 || meta.IDBase != res.IDBase {
			t.Errorf("node %s meta = %+v, want bootstrapped with s0=%q id_base=%d", id, meta, res.S0, res.IDBase)
		}

		var nextID int64
		if err := p.QueryRow(ctx, "SELECT nextval('stop_id_seq')").Scan(&nextID); err != nil {
			t.Fatalf("nextval(%s): %v", id, err)
		}
		if nextID <= 7 {
			t.Errorf("node %s nextID = %d, want > max(stop_id)=7", id, nextID)
		}
		if prev, dup := seenIDs[nextID]; dup {
			t.Errorf("PK collision between %s and %s: stop_id=%d", prev, id, nextID)
		}
		seenIDs[nextID] = id
	}
}

// testContext bounds every database and HTTP call of a test.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func mustExec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// peerCall is one bootstrap request received by a simulated leaf.
type peerCall struct {
	leaf         config.NodeID
	path         string
	rows         int
	bootstrapped bool
}

// testCluster is C's database plus two simulated leaves, each with its own
// database and the real bootstrap handlers.
type testCluster struct {
	cfg   *config.Config // C's
	pools map[config.NodeID]*pgxpool.Pool

	mu    sync.Mutex
	calls []peerCall
	// fail, if set, makes a leaf answer 503 without handling the request.
	fail func(peerCall) bool
}

func newTestCluster(t *testing.T) *testCluster {
	t.Helper()
	cl := &testCluster{
		cfg:   &config.Config{Self: config.Central, URLs: map[config.NodeID]string{}},
		pools: map[config.NodeID]*pgxpool.Pool{config.Central: testutil.NewDB(t)},
	}
	for _, leaf := range []config.NodeID{config.LeafA, config.LeafB} {
		pool := testutil.NewDB(t)
		cl.pools[leaf] = pool
		mux := http.NewServeMux()
		mux.HandleFunc("POST /internal/bootstrap/meta", HandleBootstrapMeta(&config.Config{Self: leaf}, pool))
		mux.HandleFunc("POST /internal/bootstrap/rows", HandleBootstrapRows(pool))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var payload struct {
				Rows         []ddbms.Row `json:"rows"`
				Bootstrapped bool        `json:"is_bootstrapped"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			call := peerCall{leaf, r.URL.Path, len(payload.Rows), payload.Bootstrapped}

			cl.mu.Lock()
			cl.calls = append(cl.calls, call)
			failed := cl.fail != nil && cl.fail(call)
			cl.mu.Unlock()
			if failed {
				http.Error(w, "injected failure", http.StatusServiceUnavailable)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			mux.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		cl.cfg.URLs[leaf] = srv.URL
	}
	return cl
}

func (cl *testCluster) setFail(fail func(peerCall) bool) {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	cl.fail, cl.calls = fail, nil
}

func (cl *testCluster) recorded() []peerCall {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	return append([]peerCall(nil), cl.calls...)
}

// bootstrapHTTP calls POST /admin/bootstrap on C.
func (cl *testCluster) bootstrapHTTP(ctx context.Context) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/bootstrap", nil).WithContext(ctx)
	HandleBootstrap(cl.cfg, cl.pools[config.Central]).ServeHTTP(rec, req)
	return rec
}

// checkConsistent verifies that each leaf holds exactly its fragment of C.
func (cl *testCluster) checkConsistent(t *testing.T, ctx context.Context, s0 string) {
	t.Helper()
	const sel = `SELECT count(*), COALESCE(md5(string_agg(f::text, ',' ORDER BY stop_id)), '') FROM stop f `
	for leaf, op := range map[config.NodeID]string{config.LeafA: "<", config.LeafB: ">="} {
		var wantN, gotN int64
		var wantHash, gotHash string
		q := sel + `WHERE station_code COLLATE "C" ` + op + ` $1`
		if err := cl.pools[config.Central].QueryRow(ctx, q, s0).Scan(&wantN, &wantHash); err != nil {
			t.Fatalf("hash C's fragment %s: %v", leaf.Name(), err)
		}
		if err := cl.pools[leaf].QueryRow(ctx, sel).Scan(&gotN, &gotHash); err != nil {
			t.Fatalf("hash %s: %v", leaf.Name(), err)
		}
		if gotN != wantN || gotHash != wantHash {
			t.Errorf("leaf %s = (%d, %s), want (%d, %s)", leaf.Name(), gotN, gotHash, wantN, wantHash)
		}
	}
}

func (cl *testCluster) bootstrapped(t *testing.T, ctx context.Context, id config.NodeID) bool {
	t.Helper()
	m, err := LoadMetadata(ctx, cl.pools[id])
	if err != nil {
		t.Fatalf("LoadMetadata(%s): %v", id.Name(), err)
	}
	return m.IsBootstrapped
}

// seedStations inserts perStation rows for each code, with some NULL times.
func seedStations(t *testing.T, ctx context.Context, pool *pgxpool.Pool, perStation int, codes ...string) {
	t.Helper()
	for i, code := range codes {
		mustExec(t, ctx, pool, `
			INSERT INTO stop (stop_id, rdt_id, arrival_time, departure_time, station_code)
			SELECT $1::bigint + g, g,
			       CASE WHEN g % 2 = 0 THEN TIMESTAMP '2025-01-01 08:00' END,
			       CASE WHEN g % 3 = 0 THEN TIMESTAMP '2025-01-01 08:05' END,
			       $2
			FROM generate_series(1, $3::int) g`, int64(i*perStation), code, perStation)
	}
}

func TestIntegrationOwningLeafMatchesCollateC(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testContext(t)
	for _, tc := range byteOrderCases {
		var less bool
		if err := pool.QueryRow(ctx, `SELECT $1::text COLLATE "C" < $2::text`, tc.code, tc.s0).Scan(&less); err != nil {
			t.Fatalf("compare: %v", err)
		}
		if goLess := OwningLeaf(tc.code, tc.s0) == config.LeafA; goLess != less {
			t.Errorf("(%q, %q): Go says A=%t, SQL says %t", tc.code, tc.s0, goLess, less)
		}
	}
}

func TestIntegrationBootstrapMixedCaseUsesByteOrder(t *testing.T) {
	cl := newTestCluster(t)
	ctx := testContext(t)
	// Byte order is B < C < a; a locale collation would give a < B < C.
	seedStations(t, ctx, cl.pools[config.Central], 2, "a", "B", "C")

	res, err := Bootstrap(ctx, cl.cfg, cl.pools[config.Central])
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if res.S0 != "C" || res.RowsA != 2 || res.RowsB != 4 {
		t.Errorf("result = %+v, want s0=C rows_a=2 rows_b=4", res)
	}
	cl.checkConsistent(t, ctx, res.S0)
}

func TestIntegrationBootstrapSingleStation(t *testing.T) {
	cl := newTestCluster(t)
	ctx := testContext(t)
	seedStations(t, ctx, cl.pools[config.Central], 3, "ONLY")

	res, err := Bootstrap(ctx, cl.cfg, cl.pools[config.Central])
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	want := BootstrapResult{S0: "ONLY", IDBase: 6, RowsA: 0, RowsB: 3}
	if res != want {
		t.Errorf("result = %+v, want %+v", res, want)
	}
	cl.checkConsistent(t, ctx, res.S0)
}

func TestIntegrationHandleBootstrapStatusCodes(t *testing.T) {
	t.Run("400 on an empty stop table, contacting no leaf", func(t *testing.T) {
		cl := newTestCluster(t)
		rec := cl.bootstrapHTTP(testContext(t))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body)
		}
		if calls := cl.recorded(); len(calls) != 0 {
			t.Errorf("calls = %+v, want none", calls)
		}
	})

	t.Run("500 when C's database is unavailable", func(t *testing.T) {
		cl := newTestCluster(t)
		cl.pools[config.Central].Close()
		rec := cl.bootstrapHTTP(testContext(t))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("status = %d, body = %s, want 500 with error", rec.Code, rec.Body)
		}
	})

	t.Run("500 when a leaf is unreachable", func(t *testing.T) {
		cl := newTestCluster(t)
		ctx := testContext(t)
		seedStations(t, ctx, cl.pools[config.Central], 2, "A", "B")
		dead := httptest.NewServer(http.NotFoundHandler())
		dead.Close()
		cl.cfg.URLs[config.LeafB] = dead.URL

		rec := cl.bootstrapHTTP(ctx)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body)
		}
		for _, id := range config.AllNodes {
			if cl.bootstrapped(t, ctx, id) {
				t.Errorf("node %s marked bootstrapped after a failed bootstrap", id.Name())
			}
		}
	})

	t.Run("500 when the request is cancelled while a leaf hangs", func(t *testing.T) {
		cl := newTestCluster(t)
		seed := testContext(t)
		seedStations(t, seed, cl.pools[config.Central], 2, "A", "B")
		release := make(chan struct{})
		hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		defer hung.Close()
		defer close(release)
		cl.cfg.URLs[config.LeafA] = hung.URL

		ctx, cancel := context.WithTimeout(seed, time.Second)
		defer cancel()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- cl.bootstrapHTTP(ctx) }()
		select {
		case rec := <-done:
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500 (body=%s)", rec.Code, rec.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("bootstrap ignored the request context")
		}
	})

	t.Run("200 with the summary", func(t *testing.T) {
		cl := newTestCluster(t)
		ctx := testContext(t)
		seedStations(t, ctx, cl.pools[config.Central], 2, "A", "B")

		rec := cl.bootstrapHTTP(ctx)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		want := map[string]any{"s0": "B", "id_base": 6.0, "rows_a": 2.0, "rows_b": 2.0}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v, want %v", got, want)
		}
	})
}

func TestIntegrationBootstrapRerunAfterPeerFailure(t *testing.T) {
	// A's fragment is one full batch plus one row, B's is two such stations.
	const perStation = bootstrapBatchSize + 1

	nth := func(n int, match func(peerCall) bool) func(peerCall) bool {
		seen := 0
		return func(c peerCall) bool {
			if match(c) {
				seen++
			}
			return match(c) && seen == n
		}
	}
	metaTo := func(leaf config.NodeID, final bool) func(peerCall) bool {
		return func(c peerCall) bool {
			return c.leaf == leaf && c.path == "/internal/bootstrap/meta" && c.bootstrapped == final
		}
	}
	rowsTo := func(leaf config.NodeID) func(peerCall) bool {
		return func(c peerCall) bool { return c.leaf == leaf && c.path == "/internal/bootstrap/rows" }
	}

	tests := []struct {
		name string
		fail func(peerCall) bool
		// A is already marked when only B's final META fails.
		wantABootstrapped bool
	}{
		{"initial meta to B", nth(1, metaTo(config.LeafB, false)), false},
		{"second row batch to A", nth(2, rowsTo(config.LeafA)), false},
		{"second row batch to B", nth(2, rowsTo(config.LeafB)), false},
		{"final meta to A", nth(1, metaTo(config.LeafA, true)), false},
		{"final meta to B", nth(1, metaTo(config.LeafB, true)), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := newTestCluster(t)
			ctx := testContext(t)
			poolC := cl.pools[config.Central]
			seedStations(t, ctx, poolC, perStation, "A", "B", "C")

			cl.setFail(tc.fail)
			if rec := cl.bootstrapHTTP(ctx); rec.Code != http.StatusInternalServerError {
				t.Fatalf("first run: status = %d, want 500 (body=%s)", rec.Code, rec.Body)
			}
			for id, want := range map[config.NodeID]bool{
				config.Central: false, config.LeafA: tc.wantABootstrapped, config.LeafB: false,
			} {
				if got := cl.bootstrapped(t, ctx, id); got != want {
					t.Errorf("after failure, node %s bootstrapped = %t, want %t", id.Name(), got, want)
				}
			}

			cl.setFail(nil)
			rec := cl.bootstrapHTTP(ctx)
			if rec.Code != http.StatusOK {
				t.Fatalf("re-run: status = %d, want 200 (body=%s)", rec.Code, rec.Body)
			}
			var res BootstrapResult
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("decode: %v", err)
			}
			want := BootstrapResult{S0: "B", IDBase: 3*perStation + 3, RowsA: perStation, RowsB: 2 * perStation}
			if res != want {
				t.Errorf("result = %+v, want %+v", res, want)
			}
			cl.checkConsistent(t, ctx, res.S0)

			// META(false) to both, batched ROWS, then META(true) to both.
			const meta, rows = "/internal/bootstrap/meta", "/internal/bootstrap/rows"
			wantCalls := []peerCall{
				{config.LeafA, meta, 0, false},
				{config.LeafB, meta, 0, false},
				{config.LeafA, rows, bootstrapBatchSize, false},
				{config.LeafA, rows, 1, false},
				{config.LeafB, rows, bootstrapBatchSize, false},
				{config.LeafB, rows, bootstrapBatchSize, false},
				{config.LeafB, rows, 2, false},
				{config.LeafA, meta, 0, true},
				{config.LeafB, meta, 0, true},
			}
			if calls := cl.recorded(); !reflect.DeepEqual(calls, wantCalls) {
				t.Errorf("re-run calls = %+v, want %+v", calls, wantCalls)
			}

			for _, id := range config.AllNodes {
				if !cl.bootstrapped(t, ctx, id) {
					t.Errorf("node %s not bootstrapped", id.Name())
				}
				var next int64
				if err := cl.pools[id].QueryRow(ctx, "SELECT nextval('stop_id_seq')").Scan(&next); err != nil {
					t.Fatalf("nextval: %v", err)
				}
				if wantNext := res.IDBase + NodeInsertOffset(id); next != wantNext {
					t.Errorf("node %s first id = %d, want %d", id.Name(), next, wantNext)
				}
				var n, sum int
				if err := cl.pools[id].QueryRow(ctx,
					"SELECT count(*), COALESCE(sum(last_seq), 0) FROM replication_position").Scan(&n, &sum); err != nil {
					t.Fatalf("positions: %v", err)
				}
				if n != len(Sources(id)) || sum != 0 {
					t.Errorf("node %s positions: count=%d sum=%d, want %d and 0", id.Name(), n, sum, len(Sources(id)))
				}
			}
		})
	}
}

func TestIntegrationBootstrapHandlersDatabase(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testContext(t)
	post := func(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx))
		return rec
	}
	rowsH := HandleBootstrapRows(pool)
	metaH := HandleBootstrapMeta(&config.Config{Self: config.LeafB}, pool)
	const rows = `{"rows":[{"stop_id":1,"rdt_id":2,"arrival_time":null,"departure_time":"2025-01-01T08:00:00Z","station_code":"Z"}]}`
	const meta = `{"s0":"M","id_base":3,"is_bootstrapped":true}`

	for i := 0; i < 2; i++ { // both requests are idempotent
		if rec := post(rowsH, rows); rec.Code != http.StatusOK {
			t.Fatalf("rows: status = %d (body=%s)", rec.Code, rec.Body)
		}
		if rec := post(metaH, meta); rec.Code != http.StatusOK {
			t.Fatalf("meta: status = %d (body=%s)", rec.Code, rec.Body)
		}
	}
	var n int
	var arrivalNull, departureSet bool
	if err := pool.QueryRow(ctx, `SELECT count(*), bool_and(arrival_time IS NULL),
		bool_and(departure_time = TIMESTAMP '2025-01-01 08:00') FROM stop`).Scan(&n, &arrivalNull, &departureSet); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 1 || !arrivalNull || !departureSet {
		t.Errorf("count=%d arrivalNull=%t departureSet=%t, want 1 true true", n, arrivalNull, departureSet)
	}

	pool.Close()
	if rec := post(rowsH, rows); rec.Code != http.StatusInternalServerError {
		t.Errorf("rows on closed pool: status = %d, want 500", rec.Code)
	}
	if rec := post(metaH, meta); rec.Code != http.StatusInternalServerError {
		t.Errorf("meta on closed pool: status = %d, want 500", rec.Code)
	}
}

func TestIntegrationRequireBootstrappedCaching(t *testing.T) {
	pool := testutil.NewDB(t)
	other := testutil.NewDB(t)
	ctx := testContext(t)
	meta := Metadata{S0: "M", IDBase: 3}

	wantNotBootstrapped := func(p *pgxpool.Pool, when string) {
		t.Helper()
		if m, err := RequireBootstrapped(ctx, p); !errors.Is(err, ErrNotBootstrapped) || m != nil {
			t.Fatalf("%s: got (%+v, %v), want ErrNotBootstrapped", when, m, err)
		}
	}
	wantS0 := func(s0, when string) *Metadata {
		t.Helper()
		m, err := RequireBootstrapped(ctx, pool)
		if err != nil || m.S0 != s0 {
			t.Fatalf("%s: got (%+v, %v), want s0=%q", when, m, err, s0)
		}
		return m
	}

	wantNotBootstrapped(pool, "empty table")
	if err := ApplyMetadata(ctx, pool, config.LeafA, meta); err != nil {
		t.Fatalf("apply: %v", err)
	}
	wantNotBootstrapped(pool, "bootstrapped=false")

	// A change made without ApplyMetadata is noticed: "not bootstrapped" is not cached.
	mustExec(t, ctx, pool, "UPDATE ddbms_meta SET value = 'true' WHERE key = 'bootstrapped'")
	first := wantS0("M", "after marking")
	first.S0 = "changed by caller"
	second := wantS0("M", "after caller mutated the first result")
	second.S0 = "changed by caller"

	mustExec(t, ctx, pool, "UPDATE ddbms_meta SET value = 'Q' WHERE key = 's0'")
	wantS0("M", "cached value")
	wantNotBootstrapped(other, "another pool")

	if err := ApplyMetadata(ctx, pool, config.LeafA, Metadata{S0: "R", IDBase: 3, IsBootstrapped: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	wantS0("R", "after ApplyMetadata")
	if err := ApplyMetadata(ctx, pool, config.LeafA, meta); err != nil {
		t.Fatalf("apply: %v", err)
	}
	wantNotBootstrapped(pool, "after ApplyMetadata(false)")
}

func TestIntegrationRequireBootstrappedErrorNotCached(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testContext(t)
	if err := ApplyMetadata(ctx, pool, config.LeafA, Metadata{S0: "M", IDBase: 3, IsBootstrapped: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := RequireBootstrapped(cancelled, pool); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for key, bad := range map[string]string{"id_base": "x", "bootstrapped": "maybe"} {
		var good string
		if err := pool.QueryRow(ctx, "SELECT value FROM ddbms_meta WHERE key = $1", key).Scan(&good); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		mustExec(t, ctx, pool, "UPDATE ddbms_meta SET value = $2 WHERE key = $1", key, bad)
		if _, err := RequireBootstrapped(ctx, pool); err == nil || errors.Is(err, ErrNotBootstrapped) {
			t.Errorf("bad %s: err = %v, want a parse error", key, err)
		}
		mustExec(t, ctx, pool, "UPDATE ddbms_meta SET value = $2 WHERE key = $1", key, good)
	}
	if _, err := RequireBootstrapped(ctx, pool); err != nil {
		t.Fatalf("after repair: %v", err)
	}
}

func TestIntegrationMetadataConcurrentAccess(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testContext(t)
	meta := Metadata{S0: "M", IDBase: 3, IsBootstrapped: true}
	if err := ApplyMetadata(ctx, pool, config.LeafA, meta); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				got, err := RequireBootstrapped(ctx, pool)
				if err != nil || *got != meta {
					t.Errorf("RequireBootstrapped = (%+v, %v), want %+v", got, err, meta)
					return
				}
				got.S0 = "scribble" // callers own their copy
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 20; j++ {
			if err := ApplyMetadata(ctx, pool, config.LeafA, meta); err != nil {
				t.Errorf("apply: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}

// pauseTracer holds the first ddbms_meta load after its rows have been read,
// until resume is closed.
type pauseTracer struct {
	once           sync.Once
	loaded, resume chan struct{}
}

type loadMetaKey struct{}

func (p *pauseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, loadMetaKey{}, d.SQL == queryLoadMeta)
}

func (p *pauseTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if isLoad, _ := ctx.Value(loadMetaKey{}).(bool); !isLoad {
		return
	}
	p.once.Do(func() {
		close(p.loaded)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	})
}

// A RequireBootstrapped that read the old metadata must not put it back in the
// cache after ApplyMetadata has changed it and cleared the cache.
func TestIntegrationRequireBootstrappedRacingApplyMetadata(t *testing.T) {
	base := testutil.NewDB(t)
	ctx := testContext(t)
	tracer := &pauseTracer{loaded: make(chan struct{}), resume: make(chan struct{})}
	cfg := base.Config()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open traced pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := ApplyMetadata(ctx, pool, config.LeafA, Metadata{S0: "M", IDBase: 3, IsBootstrapped: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := RequireBootstrapped(ctx, pool)
		done <- err
	}()
	select {
	case <-tracer.loaded:
	case <-ctx.Done():
		t.Fatal("metadata load never ran")
	}

	err = ApplyMetadata(ctx, pool, config.LeafA, Metadata{S0: "M", IDBase: 3, IsBootstrapped: false})
	close(tracer.resume)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("in-flight RequireBootstrapped: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("in-flight RequireBootstrapped did not return")
	}

	if m, err := RequireBootstrapped(ctx, pool); !errors.Is(err, ErrNotBootstrapped) {
		t.Errorf("got (%+v, %v), want ErrNotBootstrapped: the database says bootstrapped=false, "+
			"so a load that started before ApplyMetadata must not repopulate the cache", m, err)
	}
}
