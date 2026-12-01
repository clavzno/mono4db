package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/replication"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/testutil"
)

// count runs a query that returns one number.
func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// exec runs one statement.
func exec(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

const preparedCount = `SELECT count(*) FROM pg_prepared_xacts
	WHERE database = current_database() AND gid = $1`

// prepareInsert leaves an insert of stopID prepared under gid.
func prepareInsert(t *testing.T, pool *pgxpool.Pool, gid string, stopID int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := concurrency.Begin(ctx, pool)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	row := &ddbms.Row{StopID: stopID, RdtID: 1, StationCode: "AAA"}
	if _, err := tx.Apply(ctx, fragmentation.Op{Kind: fragmentation.OpInsert, StopID: stopID, Row: row}); err != nil {
		tx.Rollback()
		t.Fatalf("apply: %v", err)
	}
	if err := tx.Prepare(ctx, gid); err != nil {
		t.Fatalf("prepare: %v", err)
	}
}

// notReadyNode is a bootstrapped leaf A holding one row, still catching up.
func notReadyNode(t *testing.T, urls map[config.NodeID]string) (*Server, http.Handler) {
	t.Helper()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	exec(t, pool, `INSERT INTO stop (stop_id, rdt_id, station_code) VALUES (1, 7, 'AAA')`)
	s := New(testConfig(t, config.LeafA, urls), pool)
	return s, s.Routes()
}

func TestNotReadyRefusesUserWrites(t *testing.T) {
	var peerCalls atomic.Int64
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peerCalls.Add(1)
	}))
	t.Cleanup(peer.Close)
	s, h := notReadyNode(t, map[config.NodeID]string{config.Central: peer.URL, config.LeafB: peer.URL})

	body := `{"rdt_id":9,"station_code":"AAA"}`
	for _, req := range []struct{ method, path, body string }{
		{"POST", "/api/stops", body},
		{"PUT", "/api/stops/1", body},
		{"DELETE", "/api/stops/1", ""},
	} {
		t.Run(req.method, func(t *testing.T) {
			w := serve(t, h, req.method, req.path, req.body)
			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("status %d, want 503; body %s", w.Code, w.Body)
			}
		})
	}

	pool := s.node.Pool
	if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = 1 AND rdt_id = 7`); n != 1 {
		t.Error("the existing row was changed")
	}
	if n := count(t, pool, `SELECT count(*) FROM stop`); n != 1 {
		t.Errorf("stop has %d rows, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM twopc_log`); n != 0 {
		t.Errorf("twopc_log has %d entries, want 0", n)
	}
	if n := peerCalls.Load(); n != 0 {
		t.Errorf("peers got %d requests for refused writes, want 0", n)
	}
}

func TestNotReadyRefusesInternalReads(t *testing.T) {
	_, h := notReadyNode(t, nil)
	for _, path := range []string{"/internal/stops/1", "/internal/stops?station_code=AAA"} {
		if w := serve(t, h, "GET", path, ""); w.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s: status %d, want 503", path, w.Code)
		}
	}
}

// A catching-up node does not answer user reads from its own data.
func TestNotReadyForwardsUserReads(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/health", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("GET /internal/stops/1", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"stop_id":1,"rdt_id":99,"station_code":"AAA"}`)
	})
	mux.HandleFunc("GET /internal/stops", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"stop_id":1,"rdt_id":99,"station_code":"AAA"}]`)
	})
	central := httptest.NewServer(mux)
	t.Cleanup(central.Close)
	_, h := notReadyNode(t, map[config.NodeID]string{config.Central: central.URL})

	t.Run("by id", func(t *testing.T) {
		w := serve(t, h, "GET", "/api/stops/1", "")
		var got struct {
			Data     ddbms.Row     `json:"data"`
			ServedBy config.NodeID `json:"served_by"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s, err %v", w.Code, w.Body, err)
		}
		if got.ServedBy != config.Central || got.Data.RdtID != 99 {
			t.Errorf("served_by %s with rdt_id %d, want C's row (99)", got.ServedBy, got.Data.RdtID)
		}
	})
	t.Run("by station", func(t *testing.T) {
		w := serve(t, h, "GET", "/api/stops?station_code=AAA", "")
		var got struct {
			Data     []ddbms.Row   `json:"data"`
			ServedBy config.NodeID `json:"served_by"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s, err %v", w.Code, w.Body, err)
		}
		if got.ServedBy != config.Central || len(got.Data) != 1 || got.Data[0].RdtID != 99 {
			t.Errorf("got %+v, want C's row", got)
		}
	})
}

func TestNotReadyVotesNo(t *testing.T) {
	s, h := notReadyNode(t, nil)
	gid := testutil.GID("site1")
	body, err := json.Marshal(twopc.PrepareRequest{GID: gid, Op: fragmentation.Op{
		Kind: fragmentation.OpInsert, StopID: 2,
		Row: &ddbms.Row{StopID: 2, RdtID: 1, StationCode: "AAA"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	w := serve(t, h, "POST", "/internal/2pc/prepare", string(body))
	if w.Code != http.StatusConflict {
		t.Errorf("status %d, want 409", w.Code)
	}
	var vote twopc.Vote
	if err := json.Unmarshal(w.Body.Bytes(), &vote); err != nil || vote.Vote != twopc.VoteNo {
		t.Errorf("body %s, want a NO vote (err %v)", w.Body, err)
	}
	if n := count(t, s.node.Pool, preparedCount, gid); n != 0 {
		t.Error("a refused PREPARE left a prepared transaction")
	}
}

func TestNotReadyStillServesRecoveryEndpoints(t *testing.T) {
	s, h := notReadyNode(t, nil)
	pool := s.node.Pool

	t.Run("log", func(t *testing.T) {
		exec(t, pool, `INSERT INTO replication_log (gid, dest, op, stop_id, payload)
			VALUES ($1, 'site1', 'delete', 5, NULL)`, testutil.GID("site2"))
		w := serve(t, h, "GET", "/internal/log?dest=site1&after=0", "")
		var entries []replication.Entry
		if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status %d, body %s, err %v", w.Code, w.Body, err)
		}
		if len(entries) != 1 || entries[0].StopID != 5 || entries[0].Op != replication.EntryDelete {
			t.Errorf("entries %+v, want the delete of stop 5", entries)
		}
	})

	t.Run("status", func(t *testing.T) {
		gid := testutil.GID("site2")
		exec(t, pool, `INSERT INTO twopc_log (gid, participants, state) VALUES ($1, '{site1}', 'commit')`, gid)
		w := serve(t, h, "GET", "/internal/2pc/status/"+gid, "")
		if w.Code != http.StatusOK || w.Body.String() != "{\"state\":\"commit\"}\n" {
			t.Errorf("status %d, body %q, want 200 commit", w.Code, w.Body)
		}
		w = serve(t, h, "GET", "/internal/2pc/status/"+testutil.GID("site2"), "")
		if w.Code != http.StatusNotFound {
			t.Errorf("unknown gid: status %d, want 404", w.Code)
		}
	})

	for _, tc := range []struct {
		action string
		stopID int64
		rows   int
	}{{"commit", 10, 1}, {"abort", 11, 0}} {
		t.Run(tc.action, func(t *testing.T) {
			gid := testutil.GID("site1")
			prepareInsert(t, pool, gid, tc.stopID)
			body := fmt.Sprintf(`{"gid":%q}`, gid)
			// The second call checks that a repeat is acknowledged too.
			for range 2 {
				if w := serve(t, h, "POST", "/internal/2pc/"+tc.action, body); w.Code != http.StatusOK {
					t.Fatalf("status %d, want 200; body %s", w.Code, w.Body)
				}
			}
			if n := count(t, pool, preparedCount, gid); n != 0 {
				t.Error("transaction is still prepared")
			}
			if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = $1`, tc.stopID); n != tc.rows {
				t.Errorf("%d rows for stop %d, want %d", n, tc.stopID, tc.rows)
			}
		})
	}
}
