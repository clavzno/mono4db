package fragmentation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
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
