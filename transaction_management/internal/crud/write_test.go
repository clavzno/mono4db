package crud

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/twopc"
)

// liveNode is a simulated node with its own database and web app.
type liveNode struct {
	node  Node
	coord *twopc.Coordinator
	api   http.Handler
	down  atomic.Bool // the web app refuses everything with 503
}

// newLiveCluster starts three nodes. Their health endpoint stands in for
// package server's.
func newLiveCluster(t *testing.T) map[config.NodeID]*liveNode {
	t.Helper()
	urls := map[config.NodeID]string{}
	nodes := map[config.NodeID]*liveNode{}
	for _, id := range config.AllNodes {
		pool := newBootstrappedDB(t, id)
		ln := &liveNode{node: newNode(id, pool, true, urls)}
		participant := &twopc.Participant{Self: id, Pool: pool, Ready: ln.node.Ready}
		ln.coord = NewCoordinator(ln.node, participant)
		mux := apiMux(ln.node, ln.coord)
		// for RouteInfo page, EditRouteTime page
		mux.HandleFunc("GET /api/routes", HandleGetRoutes(ln.node))
		mux.HandleFunc("GET /internal/routes", HandleInternalGetRoutes(ln.node))
		mux.HandleFunc("POST /api/routes", HandleCreateRoute(ln.coord)) // for MakeRoute page
		participant.Register(mux)
		peerAPI := ownGIDs(t, id, mux)
		mux.HandleFunc("GET /internal/health", func(w http.ResponseWriter, _ *http.Request) {
			if !ln.node.Ready.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		})
		ln.api = mux
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ln.down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			peerAPI.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		urls[id] = srv.URL
		nodes[id] = ln
	}
	return nodes
}

// ownGIDs gives a node its own prepared-transaction names. PostgreSQL requires
// them to be unique per server, and here all three nodes share one server (in
// deployment each has its own). So the node's digit is appended to the gid of
// every 2PC request that arrives over HTTP.
func ownGIDs(t *testing.T, id config.NodeID, next http.Handler) http.Handler {
	t.Helper()
	suffix := string(id)[len(id)-1:]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/2pc/") {
			var body map[string]any
			dec := json.NewDecoder(r.Body)
			dec.UseNumber()
			if err := dec.Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gid, _ := body["gid"].(string)
			body["gid"] = gid + suffix
			b, err := json.Marshal(body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			r.ContentLength = int64(len(b))
		}
		next.ServeHTTP(w, r)
	})
}

// write sends a write to at, expects status, and on success waits for Phase 2.
func write(t *testing.T, nodes map[config.NodeID]*liveNode, from config.NodeID, method, target, body string, status int) WriteResponse {
	t.Helper()
	at := nodes[from]
	rec := serve(t, at.api, method, target, body)
	if rec.Code != status {
		t.Fatalf("%s %s at %s: status = %d, want %d: %s", method, target, at.node.Cfg.Self.Name(), rec.Code, status, rec.Body)
	}
	var resp WriteResponse
	if status >= 300 {
		return resp
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Decision != "commit" || resp.GID == "" {
		t.Errorf("decision = %q, gid = %q, want a committed write", resp.Decision, resp.GID)
	}
	waitCommitted(t, nodes)
	return resp
}

// waitCommitted waits for Phase 2, which runs in the background, to resolve
// every prepared transaction.
func waitCommitted(t *testing.T, nodes map[config.NodeID]*liveNode) {
	t.Helper()
	ctx := testCtx(t)
	for _, ln := range nodes {
		for preparedCount(t, ln) != 0 {
			select {
			case <-ctx.Done():
				t.Fatalf("%s still has prepared transactions", ln.node.Cfg.Self.Name())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

func preparedCount(t *testing.T, ln *liveNode) (n int) {
	t.Helper()
	err := ln.node.Pool.QueryRow(testCtx(t),
		"SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()").Scan(&n)
	if err != nil {
		t.Fatalf("count prepared transactions: %v", err)
	}
	return n
}

// wantCopies checks which nodes hold the stop, and that their copy equals want.
func wantCopies(t *testing.T, nodes map[config.NodeID]*liveNode, id int64, want *ddbms.Row, holders ...config.NodeID) {
	t.Helper()
	for nodeID, ln := range nodes {
		got, err := QueryStopByID(testCtx(t), ln.node.Pool, id)
		switch {
		case !slices.Contains(holders, nodeID):
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s: got %+v, %v; want no row", nodeID.Name(), got, err)
			}
		case err != nil:
			t.Errorf("%s: %v", nodeID.Name(), err)
		case !reflect.DeepEqual(got, *want):
			t.Errorf("%s holds %+v, want %+v", nodeID.Name(), got, *want)
		}
	}
}

func wantNothingPrepared(t *testing.T, nodes map[config.NodeID]*liveNode) {
	t.Helper()
	for id, ln := range nodes {
		if n := preparedCount(t, ln); n != 0 {
			t.Errorf("%s: %d prepared transactions left", id.Name(), n)
		}
	}
}

func TestWritesEndToEnd(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
		B = config.LeafB
	)
	nodes := newLiveCluster(t)

	// Submitted at B, which is not a participant of a write to A's fragment.
	created := write(t, nodes, B, http.MethodPost, "/api/stops",
		`{"stop_id":1,"rdt_id":5,"station_code":"ASD","arrival_time":"2025-11-01T10:00:00Z"}`, 201)
	if created.Data == nil {
		t.Fatal("create returned no data")
	}
	id := created.Data.StopID
	// Site 3 generates id_base+3, id_base+6, ...; the user's stop_id is ignored.
	if id != testIDBase+3 {
		t.Errorf("stop_id = %d, want %d", id, testIDBase+3)
	}
	if want := []config.NodeID{C, A}; !slices.Equal(created.Participants, want) || len(created.Down) != 0 {
		t.Errorf("participants = %v, down = %v, want %v and none", created.Participants, created.Down, want)
	}
	arrival := time.Date(2025, 11, 1, 10, 0, 0, 0, time.UTC)
	wantCopies(t, nodes, id, &ddbms.Row{StopID: id, RdtID: 5, ArrivalTime: &arrival, StationCode: "ASD"}, C, A)

	target := fmt.Sprintf("/api/stops/%d", id)

	// Update within A; the nullable arrival_time is cleared.
	updated := write(t, nodes, C, http.MethodPut, target, `{"rdt_id":6,"station_code":"BRU"}`, 200)
	want := &ddbms.Row{StopID: id, RdtID: 6, StationCode: "BRU"}
	if updated.Data == nil || !reflect.DeepEqual(*updated.Data, *want) {
		t.Errorf("update data = %+v, want %+v", updated.Data, want)
	}
	if exp := []config.NodeID{C, A}; !slices.Equal(updated.Participants, exp) {
		t.Errorf("participants = %v, want %v", updated.Participants, exp)
	}
	wantCopies(t, nodes, id, want, C, A)

	// Move across s0: all three take part.
	moved := write(t, nodes, A, http.MethodPut, target, `{"rdt_id":7,"station_code":"ZL","hold_ms":20}`, 200)
	want = &ddbms.Row{StopID: id, RdtID: 7, StationCode: "ZL"}
	if exp := []config.NodeID{C, A, B}; !slices.Equal(moved.Participants, exp) {
		t.Errorf("participants = %v, want %v", moved.Participants, exp)
	}
	wantCopies(t, nodes, id, want, C, B)

	deleted := write(t, nodes, A, http.MethodDelete, target+"?hold_ms=20", "", 200)
	if exp := []config.NodeID{C, B}; !slices.Equal(deleted.Participants, exp) || deleted.Data != nil {
		t.Errorf("delete: participants = %v data = %+v, want %v and no data", deleted.Participants, deleted.Data, exp)
	}
	wantCopies(t, nodes, id, nil)

	for _, from := range config.AllNodes {
		write(t, nodes, from, http.MethodPut, target, `{"rdt_id":1,"station_code":"ASD"}`, 404)
		write(t, nodes, from, http.MethodDelete, target, "", 404)
	}
	wantNothingPrepared(t, nodes)
}

// for MakeRoute page
func TestCreateRouteBatch(t *testing.T) {
	const C, A, B = config.Central, config.LeafA, config.LeafB
	const body = `{"station_codes":[" asd ","ZL","BRU"]}`

	t.Run("one route spans both leaves", func(t *testing.T) {
		nodes := newLiveCluster(t)
		rec := serve(t, nodes[B].api, http.MethodPost, "/api/routes", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		var resp createRouteResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.RdtID <= 0 {
			t.Fatalf("rdt_id = %d, want a positive ID", resp.Data.RdtID)
		}
		waitCommitted(t, nodes)
		for id, codes := range map[config.NodeID][]string{
			C: {"ASD", "BRU", "ZL"},
			A: {"ASD", "BRU"},
			B: {"ZL"},
		} {
			rows, err := QueryRouteStops(testCtx(t), nodes[id].node.Pool)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, row := range rows {
				got = append(got, row.StationCode)
				if row.RdtID != resp.Data.RdtID || row.ArrivalTime != nil || row.DepartureTime != nil {
					t.Errorf("%s: unexpected stop %+v for route %d", id.Name(), row, resp.Data.RdtID)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, codes) {
				t.Errorf("%s: station codes = %v, want %v", id.Name(), got, codes)
			}
		}
	})

	for _, tc := range []struct {
		name   string
		codes  string
		status int
	}{
		{name: "participant conflict rolls back the batch", codes: body, status: http.StatusConflict},
		{name: "owning leaf down rejects the batch", codes: body, status: http.StatusServiceUnavailable},
		{name: "one stop is invalid", codes: `{"station_codes":["ASD"]}`, status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := newLiveCluster(t)
			var existing []ddbms.Row
			if tc.status == http.StatusConflict {
				// The second stop gets central's second ID and conflicts on leaf B.
				existing = []ddbms.Row{{StopID: testIDBase + 4, RdtID: 99, StationCode: "ZL"}}
				insertRow(t, nodes[B].node.Pool, existing[0])
			}
			if tc.status == http.StatusServiceUnavailable {
				nodes[B].down.Store(true)
			}
			wantError(t, serve(t, nodes[C].api, http.MethodPost, "/api/routes", tc.codes), tc.status, "")
			waitCommitted(t, nodes)
			for id, node := range nodes {
				rows, err := QueryRouteStops(testCtx(t), node.node.Pool)
				if err != nil {
					t.Fatal(err)
				}
				var want []ddbms.Row
				if id == B {
					want = existing
				}
				if !slices.Equal(rows, want) {
					t.Errorf("%s: stops = %+v, want %+v", id.Name(), rows, want)
				}
			}
		})
	}
}

// A participant that votes NO aborts the write on every node: 409.
func TestWriteConflicts(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
	)
	nodes := newLiveCluster(t)

	t.Run("create with duplicate key on the leaf", func(t *testing.T) {
		clash := ddbms.Row{StopID: testIDBase + 1, RdtID: 99, StationCode: "ASD"} // C's next id
		insertRow(t, nodes[A].node.Pool, clash)
		write(t, nodes, C, http.MethodPost, "/api/stops", `{"rdt_id":1,"station_code":"ASD"}`, 409)
		wantCopies(t, nodes, clash.StopID, &clash, A)
		wantNothingPrepared(t, nodes)
	})

	// C has the row but its leaf does not, so the leaf votes NO.
	orphan := ddbms.Row{StopID: 11, RdtID: 1, StationCode: "ASD"}
	insertRow(t, nodes[C].node.Pool, orphan)
	t.Run("update", func(t *testing.T) {
		write(t, nodes, C, http.MethodPut, "/api/stops/11", `{"rdt_id":2,"station_code":"ASD"}`, 409)
		wantCopies(t, nodes, orphan.StopID, &orphan, C)
		wantNothingPrepared(t, nodes)
	})
	t.Run("delete", func(t *testing.T) {
		write(t, nodes, C, http.MethodDelete, "/api/stops/11", "", 409)
		wantCopies(t, nodes, orphan.StopID, &orphan, C)
		wantNothingPrepared(t, nodes)
	})

	t.Run("lock timeout", func(t *testing.T) {
		row := ddbms.Row{StopID: 12, RdtID: 1, StationCode: "ASD"}
		insertRow(t, nodes[C].node.Pool, row)
		insertRow(t, nodes[A].node.Pool, row)
		ctx := testCtx(t)
		tx, err := nodes[A].node.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "SELECT * FROM stop WHERE stop_id = 12 FOR UPDATE"); err != nil {
			t.Fatal(err)
		}
		write(t, nodes, C, http.MethodPut, "/api/stops/12", `{"rdt_id":2,"station_code":"ASD"}`, 409)
		wantCopies(t, nodes, row.StopID, &row, C, A)
		wantNothingPrepared(t, nodes)
	})
}

func TestWritesWithNodesDown(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
		B = config.LeafB
	)
	nodes := newLiveCluster(t)
	row := ddbms.Row{StopID: 21, RdtID: 1, StationCode: "ASD"}
	insertRow(t, nodes[C].node.Pool, row)
	insertRow(t, nodes[A].node.Pool, row)

	t.Run("coordinator not ready", func(t *testing.T) {
		nodes[B].node.Ready.Store(false)
		defer nodes[B].node.Ready.Store(true)
		write(t, nodes, B, http.MethodPost, "/api/stops", `{"rdt_id":1,"station_code":"ASD"}`, 503)
		write(t, nodes, B, http.MethodPut, "/api/stops/21", `{"rdt_id":2,"station_code":"ASD"}`, 503)
		write(t, nodes, B, http.MethodDelete, "/api/stops/21", "", 503)
		wantCopies(t, nodes, row.StopID, &row, C, A)
	})

	t.Run("C and owning leaf down", func(t *testing.T) {
		nodes[C].down.Store(true)
		nodes[A].down.Store(true)
		defer nodes[C].down.Store(false)
		defer nodes[A].down.Store(false)
		write(t, nodes, B, http.MethodPost, "/api/stops", `{"rdt_id":1,"station_code":"ASD"}`, 503)
		// The row can't even be looked up: B can't hold it and A may.
		write(t, nodes, B, http.MethodPut, "/api/stops/21", `{"rdt_id":2,"station_code":"ASD"}`, 503)
		write(t, nodes, B, http.MethodDelete, "/api/stops/21", "", 503)
		wantCopies(t, nodes, row.StopID, &row, C, A)
	})

	t.Run("move while C is down", func(t *testing.T) {
		nodes[C].down.Store(true)
		defer nodes[C].down.Store(false)
		write(t, nodes, A, http.MethodPut, "/api/stops/21", `{"rdt_id":2,"station_code":"ZL"}`, 503)
		wantCopies(t, nodes, row.StopID, &row, C, A)
	})

	t.Run("leaf down", func(t *testing.T) {
		nodes[A].down.Store(true)
		defer nodes[A].down.Store(false)
		resp := write(t, nodes, B, http.MethodPost, "/api/stops", `{"rdt_id":3,"station_code":"ASD"}`, 201)
		if !slices.Equal(resp.Participants, []config.NodeID{C}) || !slices.Equal(resp.Down, []config.NodeID{A}) {
			t.Fatalf("participants = %v, down = %v, want [C] and [A]", resp.Participants, resp.Down)
		}
		wantCopies(t, nodes, resp.Data.StopID, resp.Data, C)
		var logged int
		err := nodes[C].node.Pool.QueryRow(testCtx(t),
			"SELECT count(*) FROM replication_log WHERE dest = $1 AND stop_id = $2", string(A), resp.Data.StopID).Scan(&logged)
		if err != nil || logged != 1 {
			t.Errorf("C logged %d entries for A (err %v), want 1", logged, err)
		}
	})
	wantNothingPrepared(t, nodes)
}

// docs/ddbms.md, "2PC Algorithm" step 8: once every participant has
// acknowledged, the coordinator logs the write as done.
func TestWriteIsLoggedDone(t *testing.T) {
	nodes := newLiveCluster(t)
	resp := write(t, nodes, config.Central, http.MethodPost, "/api/stops", `{"rdt_id":1,"station_code":"ASD"}`, 201)

	var state string
	for deadline := time.Now().Add(3 * time.Second); state != "done" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		err := nodes[config.Central].node.Pool.QueryRow(testCtx(t),
			"SELECT state FROM twopc_log WHERE gid = $1", resp.GID).Scan(&state)
		if err != nil {
			t.Fatalf("read twopc_log: %v", err)
		}
	}
	if state != "done" {
		t.Errorf("twopc_log state = %q 3s after every participant committed, want \"done\"", state)
	}
}
