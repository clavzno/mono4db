package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/crud"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/httpx"
	"transaction_management/internal/testutil"
)

// readCluster holds three live in-process nodes (C, A, B), each backed by its
// own isolated PostgreSQL database and served over httptest.Server.
type readCluster struct {
	servers map[config.NodeID]*Server
	http    map[config.NodeID]*httptest.Server
	pools   map[config.NodeID]*pgxpool.Pool
	client  *http.Client
}

// newReadCluster creates a bootstrapped, ready 3-node cluster with isolated
// PostgreSQL databases and wires all three httptest.Server instances together.
func newReadCluster(t *testing.T) *readCluster {
	t.Helper()

	pools := make(map[config.NodeID]*pgxpool.Pool, len(config.AllNodes))
	unstarted := make(map[config.NodeID]*httptest.Server, len(config.AllNodes))
	urls := make(map[config.NodeID]string, len(config.AllNodes))

	for _, id := range config.AllNodes {
		pool := testutil.NewDB(t)
		bootstrap(t, pool, id)
		pools[id] = pool

		ts := httptest.NewUnstartedServer(nil)
		unstarted[id] = ts
		urls[id] = "http://" + ts.Listener.Addr().String()
	}

	servers := make(map[config.NodeID]*Server, len(config.AllNodes))
	for _, id := range config.AllNodes {
		srv := New(testConfig(t, id, urls), pools[id])
		srv.node.Ready.Store(true)
		servers[id] = srv

		ts := unstarted[id]
		ts.Config.Handler = srv.Routes()
		ts.Start()
		t.Cleanup(ts.Close)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	return &readCluster{
		servers: servers,
		http:    unstarted,
		pools:   pools,
		client:  client,
	}
}

// seedRow inserts row into C and its owning leaf according to testS0.
func (c *readCluster) seedRow(t *testing.T, row ddbms.Row) {
	t.Helper()
	owner := fragmentation.OwningLeaf(row.StationCode, testS0)
	for _, id := range []config.NodeID{config.Central, owner} {
		exec(t, c.pools[id], `
			INSERT INTO stop (stop_id, rdt_id, arrival_time, departure_time, station_code)
			VALUES ($1, $2, $3, $4, $5)`,
			row.StopID, row.RdtID, row.ArrivalTime, row.DepartureTime, row.StationCode,
		)
	}
}

// getStop sends GET /api/stops/{stopID} to node id and decodes StopResponse.
func (c *readCluster) getStop(ctx context.Context, id config.NodeID, stopID int64) (int, crud.StopResponse, string, error) {
	url := fmt.Sprintf("%s/api/stops/%d", c.http[id].URL, stopID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, crud.StopResponse{}, "", err
	}
	res, err := c.client.Do(req)
	if err != nil {
		return 0, crud.StopResponse{}, "", err
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, crud.StopResponse{}, "", err
	}
	var body crud.StopResponse
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &body); err != nil {
			return res.StatusCode, crud.StopResponse{}, string(raw), fmt.Errorf("decode body: %w", err)
		}
	}
	return res.StatusCode, body, string(raw), nil
}

// getStopsByStation sends GET /api/stops?station_code={code} to node id and decodes StopsResponse.
func (c *readCluster) getStopsByStation(ctx context.Context, id config.NodeID, stationCode string) (int, crud.StopsResponse, string, error) {
	url := fmt.Sprintf("%s/api/stops?station_code=%s", c.http[id].URL, stationCode)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, crud.StopsResponse{}, "", err
	}
	res, err := c.client.Do(req)
	if err != nil {
		return 0, crud.StopsResponse{}, "", err
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, crud.StopsResponse{}, "", err
	}
	var body crud.StopsResponse
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &body); err != nil {
			return res.StatusCode, crud.StopsResponse{}, string(raw), fmt.Errorf("decode body: %w", err)
		}
	}
	return res.StatusCode, body, string(raw), nil
}

// assertConsistent checks the ddbms.md post-condition invariants across C, A, and B:
//   - R_A ∩ R_B = ∅
//   - R_A ∪ R_B = R_C (count + MD5 fragment hash match)
//   - pg_prepared_xacts count == 0 on all three DBs
//   - replication_log count == 0 on all three DBs
func (c *readCluster) assertConsistent(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Check R_A ∩ R_B = ∅ and fragment placement.
	if n := count(t, c.pools[config.LeafA], `SELECT count(*) FROM stop WHERE station_code COLLATE "C" >= $1`, testS0); n != 0 {
		t.Errorf("leaf A holds %d rows with station_code >= %q, want 0", n, testS0)
	}
	if n := count(t, c.pools[config.LeafB], `SELECT count(*) FROM stop WHERE station_code COLLATE "C" < $1`, testS0); n != 0 {
		t.Errorf("leaf B holds %d rows with station_code < %q, want 0", n, testS0)
	}

	idsA := fetchStopIDs(t, ctx, c.pools[config.LeafA])
	idsB := fetchStopIDs(t, ctx, c.pools[config.LeafB])
	for _, id := range idsA {
		if slices.Contains(idsB, id) {
			t.Errorf("R_A ∩ R_B is non-empty: stop_id %d exists on both A and B", id)
		}
	}

	// Check fragment counts and MD5 hashes against C (per docs/ddbms.md Consistency Check).
	hashQuery := `SELECT count(*), coalesce(md5(string_agg(f::text, ',' ORDER BY stop_id)), '') FROM stop f`

	cFragACount, cFragAHash := fragmentDigest(t, ctx, c.pools[config.Central], hashQuery+` WHERE station_code COLLATE "C" < $1`, testS0)
	aCount, aHash := fragmentDigest(t, ctx, c.pools[config.LeafA], hashQuery)
	if cFragACount != aCount || cFragAHash != aHash {
		t.Errorf("fragment A mismatch: C=(%d, %s), A=(%d, %s)", cFragACount, cFragAHash, aCount, aHash)
	}

	cFragBCount, cFragBHash := fragmentDigest(t, ctx, c.pools[config.Central], hashQuery+` WHERE station_code COLLATE "C" >= $1`, testS0)
	bCount, bHash := fragmentDigest(t, ctx, c.pools[config.LeafB], hashQuery)
	if cFragBCount != bCount || cFragBHash != bHash {
		t.Errorf("fragment B mismatch: C=(%d, %s), B=(%d, %s)", cFragBCount, cFragBHash, bCount, bHash)
	}

	cTotal := count(t, c.pools[config.Central], `SELECT count(*) FROM stop`)
	if aCount+bCount != cTotal {
		t.Errorf("|R_A| + |R_B| = %d + %d, want |R_C| = %d", aCount, bCount, cTotal)
	}

	// No prepared transactions or replication log entries left behind.
	for _, id := range config.AllNodes {
		if n := count(t, c.pools[id], `SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()`); n != 0 {
			t.Errorf("node %s (%s): pg_prepared_xacts = %d, want 0", id.Name(), id, n)
		}
		if n := count(t, c.pools[id], `SELECT count(*) FROM replication_log`); n != 0 {
			t.Errorf("node %s (%s): replication_log = %d, want 0", id.Name(), id, n)
		}
	}
}

func fetchStopIDs(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT stop_id FROM stop ORDER BY stop_id`)
	if err != nil {
		t.Fatalf("query stop_ids: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan stop_id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
	return ids
}

func fragmentDigest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) (int, string) {
	t.Helper()
	var n int
	var hash string
	if err := pool.QueryRow(ctx, query, args...).Scan(&n, &hash); err != nil {
		t.Fatalf("fragment digest (%s): %v", query, err)
	}
	return n, hash
}

func timePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func rowsEqual(a, b ddbms.Row) bool {
	if a.StopID != b.StopID || a.RdtID != b.RdtID || a.StationCode != b.StationCode {
		return false
	}
	return timesEqual(a.ArrivalTime, b.ArrivalTime) && timesEqual(a.DepartureTime, b.DepartureTime)
}

func timesEqual(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}

func rowSlicesEqual(a, b []ddbms.Row) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !rowsEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// TestCase1ConcurrentReadsSameRow verifies Step 3, Case #1 (R1): concurrent
// GET /api/stops/{stop_id} reads for the same row across all three nodes (A, B, C)
// return 200 OK with identical row contents, route according to R(q), do not block,
// and leave the cluster consistent.
func TestCase1ConcurrentReadsSameRow(t *testing.T) {
	cluster := newReadCluster(t)

	rowA := ddbms.Row{
		StopID:        101,
		RdtID:         1001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 1, 8, 15, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 1, 8, 20, 0, 0, time.UTC)),
		StationCode:   "AMS", // "AMS" < "M" -> leaf A (site2)
	}
	rowB := ddbms.Row{
		StopID:        201,
		RdtID:         2001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 1, 9, 45, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 1, 9, 50, 0, 0, time.UTC)),
		StationCode:   "UT", // "UT" >= "M" -> leaf B (site3)
	}
	// Byte-order (COLLATE "C") check: lowercase 'a' (0x61) >= 'M' (0x4D) -> leaf B.
	rowBLower := ddbms.Row{
		StopID:      202,
		RdtID:       2002,
		StationCode: "asd",
	}

	cluster.seedRow(t, rowA)
	cluster.seedRow(t, rowB)
	cluster.seedRow(t, rowBLower)

	cases := []struct {
		name           string
		row            ddbms.Row
		readersPerNode int
		wantServedBy   map[config.NodeID]config.NodeID
	}{
		{
			name:           "r_A single reader per node",
			row:            rowA,
			readersPerNode: 1,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafA:   config.LeafA,   // A serves locally (site2)
				config.LeafB:   config.Central, // B forwards to C (site1)
				config.Central: config.Central, // C serves locally (site1)
			},
		},
		{
			name:           "r_A burst of concurrent readers per node",
			row:            rowA,
			readersPerNode: 8,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafA:   config.LeafA,
				config.LeafB:   config.Central,
				config.Central: config.Central,
			},
		},
		{
			name:           "r_B single reader per node",
			row:            rowB,
			readersPerNode: 1,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafB:   config.LeafB,   // B serves locally (site3)
				config.LeafA:   config.Central, // A forwards to C (site1)
				config.Central: config.Central, // C serves locally (site1)
			},
		},
		{
			name:           "r_B burst of concurrent readers per node",
			row:            rowB,
			readersPerNode: 8,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafB:   config.LeafB,
				config.LeafA:   config.Central,
				config.Central: config.Central,
			},
		},
		{
			name:           "r_B lowercase byte-order station concurrent readers",
			row:            rowBLower,
			readersPerNode: 4,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafB:   config.LeafB,
				config.LeafA:   config.Central,
				config.Central: config.Central,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				node   config.NodeID
				status int
				resp   crud.StopResponse
				raw    string
				err    error
			}

			total := len(config.AllNodes) * tc.readersPerNode
			results := make([]result, total)

			var ready sync.WaitGroup
			ready.Add(total)
			start := make(chan struct{})

			var wg sync.WaitGroup
			wg.Add(total)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			idx := 0
			for _, nodeID := range config.AllNodes {
				for range tc.readersPerNode {
					slot := idx
					id := nodeID
					idx++
					go func() {
						defer wg.Done()
						ready.Done()
						<-start
						status, resp, raw, err := cluster.getStop(ctx, id, tc.row.StopID)
						results[slot] = result{node: id, status: status, resp: resp, raw: raw, err: err}
					}()
				}
			}

			ready.Wait()
			within(t, 5*time.Second, tc.name, func() {
				close(start)
				wg.Wait()
			})

			for i, r := range results {
				if r.err != nil {
					t.Errorf("reader %d on %s (%s): request error: %v", i, r.node.Name(), r.node, r.err)
					continue
				}
				if r.status != http.StatusOK {
					t.Errorf("reader %d on %s (%s): status %d, want 200; body=%s", i, r.node.Name(), r.node, r.status, r.raw)
					continue
				}
				if !rowsEqual(r.resp.Data, tc.row) {
					t.Errorf("reader %d on %s (%s): got row %+v, want %+v", i, r.node.Name(), r.node, r.resp.Data, tc.row)
				}
				if want := tc.wantServedBy[r.node]; r.resp.ServedBy != want {
					t.Errorf("reader %d on %s (%s): served_by=%s, want %s (per docs/ddbms.md R(q))",
						i, r.node.Name(), r.node, r.resp.ServedBy, want)
				}
			}
		})
	}

	// Verify seeded rows are unchanged and cluster satisfies all post-condition invariants.
	for _, want := range []ddbms.Row{rowA, rowB, rowBLower} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got, err := crud.QueryStopByID(ctx, cluster.pools[config.Central], want.StopID)
		cancel()
		if err != nil {
			t.Fatalf("post-check QueryStopByID(%d) on C: %v", want.StopID, err)
		}
		if !rowsEqual(got, want) {
			t.Errorf("post-check row %d changed: got %+v, want %+v", want.StopID, got, want)
		}
	}
	cluster.assertConsistent(t)
}

// TestCase1ConcurrentStationReads verifies concurrent GET /api/stops?station_code=:code
// reads across all three nodes return identical ordered row sets, route per R(q),
// and do not block.
func TestCase1ConcurrentStationReads(t *testing.T) {
	cluster := newReadCluster(t)

	stationARows := []ddbms.Row{
		{
			StopID:        110,
			RdtID:         1100,
			ArrivalTime:   timePtr(time.Date(2026, 5, 2, 7, 0, 0, 0, time.UTC)),
			DepartureTime: timePtr(time.Date(2026, 5, 2, 7, 5, 0, 0, time.UTC)),
			StationCode:   "AMS",
		},
		{
			StopID:        111,
			RdtID:         1101,
			ArrivalTime:   nil,
			DepartureTime: timePtr(time.Date(2026, 5, 2, 7, 30, 0, 0, time.UTC)),
			StationCode:   "AMS",
		},
		{
			StopID:        112,
			RdtID:         1102,
			ArrivalTime:   nil,
			DepartureTime: nil,
			StationCode:   "AMS",
		},
	}
	stationBRows := []ddbms.Row{
		{
			StopID:        210,
			RdtID:         2100,
			ArrivalTime:   timePtr(time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)),
			DepartureTime: nil,
			StationCode:   "UT",
		},
		{
			StopID:        211,
			RdtID:         2101,
			ArrivalTime:   timePtr(time.Date(2026, 5, 2, 10, 15, 0, 0, time.UTC)),
			DepartureTime: timePtr(time.Date(2026, 5, 2, 10, 20, 0, 0, time.UTC)),
			StationCode:   "UT",
		},
	}

	// Seed out of order to verify ORDER BY stop_id across all nodes.
	for i := len(stationARows) - 1; i >= 0; i-- {
		cluster.seedRow(t, stationARows[i])
	}
	for i := len(stationBRows) - 1; i >= 0; i-- {
		cluster.seedRow(t, stationBRows[i])
	}

	cases := []struct {
		name         string
		stationCode  string
		wantRows     []ddbms.Row
		wantServedBy map[config.NodeID]config.NodeID
	}{
		{
			name:        "station in fragment A",
			stationCode: "AMS",
			wantRows:    stationARows,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafA:   config.LeafA,
				config.LeafB:   config.Central,
				config.Central: config.Central,
			},
		},
		{
			name:        "station in fragment B",
			stationCode: "UT",
			wantRows:    stationBRows,
			wantServedBy: map[config.NodeID]config.NodeID{
				config.LeafB:   config.LeafB,
				config.LeafA:   config.Central,
				config.Central: config.Central,
			},
		},
	}

	const readersPerNode = 6
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				node   config.NodeID
				status int
				resp   crud.StopsResponse
				raw    string
				err    error
			}

			total := len(config.AllNodes) * readersPerNode
			results := make([]result, total)

			var ready sync.WaitGroup
			ready.Add(total)
			start := make(chan struct{})

			var wg sync.WaitGroup
			wg.Add(total)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			idx := 0
			for _, nodeID := range config.AllNodes {
				for range readersPerNode {
					slot := idx
					id := nodeID
					idx++
					go func() {
						defer wg.Done()
						ready.Done()
						<-start
						status, resp, raw, err := cluster.getStopsByStation(ctx, id, tc.stationCode)
						results[slot] = result{node: id, status: status, resp: resp, raw: raw, err: err}
					}()
				}
			}

			ready.Wait()
			within(t, 5*time.Second, tc.name, func() {
				close(start)
				wg.Wait()
			})

			for i, r := range results {
				if r.err != nil {
					t.Errorf("reader %d on %s (%s): request error: %v", i, r.node.Name(), r.node, r.err)
					continue
				}
				if r.status != http.StatusOK {
					t.Errorf("reader %d on %s (%s): status %d, want 200; body=%s", i, r.node.Name(), r.node, r.status, r.raw)
					continue
				}
				if !rowSlicesEqual(r.resp.Data, tc.wantRows) {
					t.Errorf("reader %d on %s (%s): got rows %+v, want %+v", i, r.node.Name(), r.node, r.resp.Data, tc.wantRows)
				}
				if want := tc.wantServedBy[r.node]; r.resp.ServedBy != want {
					t.Errorf("reader %d on %s (%s): served_by=%s, want %s", i, r.node.Name(), r.node, r.resp.ServedBy, want)
				}
			}
		})
	}

	cluster.assertConsistent(t)
}

// TestCase1ConcurrentReadsUnderNodeUnavailability verifies R(q) fallback during
// concurrent reads when either C or a leaf node is unavailable (503 not-ready or
// unreachable).
func TestCase1ConcurrentReadsUnderNodeUnavailability(t *testing.T) {
	rowA := ddbms.Row{
		StopID:        301,
		RdtID:         3001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 3, 12, 5, 0, 0, time.UTC)),
		StationCode:   "AMS",
	}
	rowB := ddbms.Row{
		StopID:        401,
		RdtID:         4001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 3, 13, 0, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 3, 13, 5, 0, 0, time.UTC)),
		StationCode:   "UT",
	}

	runConcurrentByID := func(t *testing.T, cluster *readCluster, nodes []config.NodeID, row ddbms.Row, wantServedBy config.NodeID) {
		t.Helper()
		const readersPerNode = 5
		total := len(nodes) * readersPerNode

		type result struct {
			node   config.NodeID
			status int
			resp   crud.StopResponse
			raw    string
			err    error
		}
		results := make([]result, total)

		var ready sync.WaitGroup
		ready.Add(total)
		start := make(chan struct{})

		var wg sync.WaitGroup
		wg.Add(total)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		idx := 0
		for _, nodeID := range nodes {
			for range readersPerNode {
				slot := idx
				id := nodeID
				idx++
				go func() {
					defer wg.Done()
					ready.Done()
					<-start
					status, resp, raw, err := cluster.getStop(ctx, id, row.StopID)
					results[slot] = result{node: id, status: status, resp: resp, raw: raw, err: err}
				}()
			}
		}

		ready.Wait()
		within(t, 5*time.Second, t.Name(), func() {
			close(start)
			wg.Wait()
		})

		for i, r := range results {
			if r.err != nil {
				t.Errorf("reader %d on %s (%s): request error: %v", i, r.node.Name(), r.node, r.err)
				continue
			}
			if r.status != http.StatusOK {
				t.Errorf("reader %d on %s (%s): status %d, want 200; body=%s", i, r.node.Name(), r.node, r.status, r.raw)
				continue
			}
			if !rowsEqual(r.resp.Data, row) {
				t.Errorf("reader %d on %s (%s): got row %+v, want %+v", i, r.node.Name(), r.node, r.resp.Data, row)
			}
			if r.resp.ServedBy != wantServedBy {
				t.Errorf("reader %d on %s (%s): served_by=%s, want %s", i, r.node.Name(), r.node, r.resp.ServedBy, wantServedBy)
			}
		}
	}

	t.Run("C not ready (503): A and B concurrently read r_A via site2", func(t *testing.T) {
		cluster := newReadCluster(t)
		cluster.seedRow(t, rowA)
		cluster.seedRow(t, rowB)

		cluster.servers[config.Central].node.Ready.Store(false)
		runConcurrentByID(t, cluster, []config.NodeID{config.LeafA, config.LeafB}, rowA, config.LeafA)
		cluster.assertConsistent(t)
	})

	t.Run("C unreachable (closed): A and B concurrently read r_A via site2", func(t *testing.T) {
		cluster := newReadCluster(t)
		cluster.seedRow(t, rowA)
		cluster.seedRow(t, rowB)

		cluster.http[config.Central].Close()
		runConcurrentByID(t, cluster, []config.NodeID{config.LeafA, config.LeafB}, rowA, config.LeafA)
		cluster.assertConsistent(t)
	})

	t.Run("A not ready (503): B and C concurrently read r_A via site1", func(t *testing.T) {
		cluster := newReadCluster(t)
		cluster.seedRow(t, rowA)
		cluster.seedRow(t, rowB)

		cluster.servers[config.LeafA].node.Ready.Store(false)
		runConcurrentByID(t, cluster, []config.NodeID{config.LeafB, config.Central}, rowA, config.Central)
		cluster.assertConsistent(t)
	})

	t.Run("A unreachable (closed): B and C concurrently read r_A via site1", func(t *testing.T) {
		cluster := newReadCluster(t)
		cluster.seedRow(t, rowA)
		cluster.seedRow(t, rowB)

		cluster.http[config.LeafA].Close()
		runConcurrentByID(t, cluster, []config.NodeID{config.LeafB, config.Central}, rowA, config.Central)
		cluster.assertConsistent(t)
	})

	t.Run("B not ready (503): A and C concurrently read r_B via site1", func(t *testing.T) {
		cluster := newReadCluster(t)
		cluster.seedRow(t, rowA)
		cluster.seedRow(t, rowB)

		cluster.servers[config.LeafB].node.Ready.Store(false)
		runConcurrentByID(t, cluster, []config.NodeID{config.LeafA, config.Central}, rowB, config.Central)
		cluster.assertConsistent(t)
	})
}

// TestCase1ConcurrentReadsOfflineRouting exercises concurrent read routing and
// HTTP peer fan-out with fake httptest.Server peers and no PostgreSQL dependency,
// so `go test -race -count=1 ./internal/server` verifies concurrent read behavior
// even when TEST_DB_URL is unset.
func TestCase1ConcurrentReadsOfflineRouting(t *testing.T) {
	rowA := ddbms.Row{
		StopID:        101,
		RdtID:         1001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 1, 8, 15, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 1, 8, 20, 0, 0, time.UTC)),
		StationCode:   "AMS",
	}
	rowB := ddbms.Row{
		StopID:        201,
		RdtID:         2001,
		ArrivalTime:   timePtr(time.Date(2026, 5, 1, 9, 45, 0, 0, time.UTC)),
		DepartureTime: timePtr(time.Date(2026, 5, 1, 9, 50, 0, 0, time.UTC)),
		StationCode:   "UT",
	}

	type fakeReadNode struct {
		id     config.NodeID
		rows   map[int64]ddbms.Row
		up     atomic.Bool
		server *httptest.Server
	}

	newFakeNode := func(id config.NodeID, rows ...ddbms.Row) *fakeReadNode {
		fn := &fakeReadNode{id: id, rows: make(map[int64]ddbms.Row, len(rows))}
		fn.up.Store(true)
		for _, r := range rows {
			fn.rows[r.StopID] = r
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /internal/health", func(w http.ResponseWriter, _ *http.Request) {
			if !fn.up.Load() {
				httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "down"})
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		})
		mux.HandleFunc("GET /internal/stops/{stop_id}", func(w http.ResponseWriter, r *http.Request) {
			if !fn.up.Load() {
				httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "not ready"})
				return
			}
			var stopID int64
			if _, err := fmt.Sscanf(r.PathValue("stop_id"), "%d", &stopID); err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
				return
			}
			row, ok := fn.rows[stopID]
			if !ok {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			httpx.WriteJSON(w, http.StatusOK, row)
		})
		fn.server = httptest.NewServer(mux)
		t.Cleanup(fn.server.Close)
		return fn
	}

	nodes := map[config.NodeID]*fakeReadNode{
		config.Central: newFakeNode(config.Central, rowA, rowB),
		config.LeafA:   newFakeNode(config.LeafA, rowA),
		config.LeafB:   newFakeNode(config.LeafB, rowB),
	}

	client := &http.Client{Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	// simulateRead mimics RouteStopByID's R(q) routing: local copy first if up,
	// otherwise fragmentation.ReadTargets over HTTP peers.
	simulateRead := func(ctx context.Context, self config.NodeID, stopID int64) (crud.StopResponse, error) {
		if local := nodes[self]; local.up.Load() {
			if row, ok := local.rows[stopID]; ok {
				return crud.StopResponse{Data: row, ServedBy: self}, nil
			}
		}
		isUp := func(id config.NodeID) bool {
			if id == self {
				return nodes[self].up.Load()
			}
			return ddbms.IsPeerHealthy(ctx, client, nodes[id].server.URL)
		}
		targets, _, err := fragmentation.ReadTargets(nil, testS0, isUp)
		if err != nil {
			return crud.StopResponse{}, err
		}
		for _, target := range targets {
			if target == self {
				continue
			}
			var row ddbms.Row
			status, err := httpx.GetJSON(ctx, client, fmt.Sprintf("%s/internal/stops/%d", nodes[target].server.URL, stopID), &row)
			if err == nil && status == http.StatusOK {
				return crud.StopResponse{Data: row, ServedBy: target}, nil
			}
		}
		return crud.StopResponse{}, crud.ErrNotFound
	}

	t.Run("all nodes up concurrent reads of r_A", func(t *testing.T) {
		const readersPerNode = 6
		total := len(config.AllNodes) * readersPerNode
		wantServedBy := map[config.NodeID]config.NodeID{
			config.LeafA:   config.LeafA,
			config.LeafB:   config.Central,
			config.Central: config.Central,
		}

		type result struct {
			node config.NodeID
			resp crud.StopResponse
			err  error
		}
		results := make([]result, total)

		var ready, wg sync.WaitGroup
		ready.Add(total)
		wg.Add(total)
		start := make(chan struct{})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		idx := 0
		for _, nodeID := range config.AllNodes {
			for range readersPerNode {
				slot := idx
				id := nodeID
				idx++
				go func() {
					defer wg.Done()
					ready.Done()
					<-start
					resp, err := simulateRead(ctx, id, rowA.StopID)
					results[slot] = result{node: id, resp: resp, err: err}
				}()
			}
		}

		ready.Wait()
		within(t, 5*time.Second, "offline all-up concurrent reads", func() {
			close(start)
			wg.Wait()
		})

		for i, r := range results {
			if r.err != nil {
				t.Errorf("reader %d on %s: %v", i, r.node.Name(), r.err)
				continue
			}
			if !rowsEqual(r.resp.Data, rowA) {
				t.Errorf("reader %d on %s: got %+v, want %+v", i, r.node.Name(), r.resp.Data, rowA)
			}
			if r.resp.ServedBy != wantServedBy[r.node] {
				t.Errorf("reader %d on %s: served_by=%s, want %s", i, r.node.Name(), r.resp.ServedBy, wantServedBy[r.node])
			}
		}
	})

	t.Run("C down concurrent fallback reads of r_A at A and B", func(t *testing.T) {
		nodes[config.Central].up.Store(false)
		defer nodes[config.Central].up.Store(true)

		readers := []config.NodeID{config.LeafA, config.LeafB}
		const readersPerNode = 6
		total := len(readers) * readersPerNode

		type result struct {
			node config.NodeID
			resp crud.StopResponse
			err  error
		}
		results := make([]result, total)

		var ready, wg sync.WaitGroup
		ready.Add(total)
		wg.Add(total)
		start := make(chan struct{})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		idx := 0
		for _, nodeID := range readers {
			for range readersPerNode {
				slot := idx
				id := nodeID
				idx++
				go func() {
					defer wg.Done()
					ready.Done()
					<-start
					resp, err := simulateRead(ctx, id, rowA.StopID)
					results[slot] = result{node: id, resp: resp, err: err}
				}()
			}
		}

		ready.Wait()
		within(t, 5*time.Second, "offline C-down concurrent fallback reads", func() {
			close(start)
			wg.Wait()
		})

		for i, r := range results {
			if r.err != nil {
				t.Errorf("reader %d on %s: %v", i, r.node.Name(), r.err)
				continue
			}
			if !rowsEqual(r.resp.Data, rowA) {
				t.Errorf("reader %d on %s: got %+v, want %+v", i, r.node.Name(), r.resp.Data, rowA)
			}
			if r.resp.ServedBy != config.LeafA {
				t.Errorf("reader %d on %s: served_by=%s, want %s", i, r.node.Name(), r.resp.ServedBy, config.LeafA)
			}
		}
	})

	t.Run("real server.Routes not-ready concurrent internal reads return 503", func(t *testing.T) {
		s := New(testConfig(t, config.LeafA, nil), downPool(t))
		ts := httptest.NewServer(s.Routes())
		t.Cleanup(ts.Close)

		const workers = 8
		codes := make([]int, workers)
		errs := make([]error, workers)

		var ready, wg sync.WaitGroup
		ready.Add(workers)
		wg.Add(workers)
		start := make(chan struct{})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		for i := range workers {
			slot := i
			path := "/internal/stops/101"
			if slot%2 == 1 {
				path = "/internal/stops?station_code=AMS"
			}
			go func() {
				defer wg.Done()
				ready.Done()
				<-start
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
				if err != nil {
					errs[slot] = err
					return
				}
				res, err := client.Do(req)
				if err != nil {
					errs[slot] = err
					return
				}
				defer res.Body.Close()
				_, _ = io.Copy(io.Discard, res.Body)
				codes[slot] = res.StatusCode
			}()
		}

		ready.Wait()
		within(t, 5*time.Second, "offline not-ready concurrent internal reads", func() {
			close(start)
			wg.Wait()
		})

		for i := range workers {
			if errs[i] != nil {
				t.Errorf("worker %d: %v", i, errs[i])
			} else if codes[i] != http.StatusServiceUnavailable {
				t.Errorf("worker %d: status %d, want 503", i, codes[i])
			}
		}
	})
}
