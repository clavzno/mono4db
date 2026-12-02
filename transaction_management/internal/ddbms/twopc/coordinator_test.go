package twopc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
)

// checkLogged verifies the log of a committed write. Whether it reaches done is
// TestLogReachesDone's business.
func (c *cluster) checkLogged(at config.NodeID, res Result) {
	c.t.Helper()
	if !regexp.MustCompile(`^` + string(at) + `-[0-9]+$`).MatchString(res.GID) {
		c.t.Errorf("gid = %q, want %s-<n>", res.GID, at)
	}
	if s := c.logState(at, res.GID); s != StateCommit && s != StateDone {
		c.t.Errorf("log state = %q, want commit or done", s)
	}
	ids := make([]string, len(res.Participants))
	for i, id := range res.Participants {
		ids[i] = string(id)
	}
	got := c.strings(at, `SELECT array_to_string(participants, ',') FROM twopc_log WHERE gid = $1`, res.GID)
	if want := []string{strings.Join(ids, ",")}; !slices.Equal(got, want) {
		c.t.Errorf("logged participants = %v, want %v", got, want)
	}
}

func TestCoordinateWrites(t *testing.T) {
	// The first stop_id each coordinator generates: id_base + offset.
	newRow := func(at config.NodeID, station string) string {
		return fmt.Sprintf("%d|99|-|-|%s", testIDBase+fragmentation.NodeInsertOffset(at), station)
	}
	type rows = []string
	tests := []struct {
		name  string
		op    fragmentation.Op
		parts []config.NodeID
		want  func(at config.NodeID) (cRows, aRows, bRows rows)
	}{
		{"insert into A", insertOp("BBB"), []config.NodeID{nC, nA}, func(at config.NodeID) (rows, rows, rows) {
			n := newRow(at, "BBB")
			return rows{seedA, seedB, n}, rows{seedA, n}, rows{seedB}
		}},
		{"insert at s0 goes to B", insertOp(testS0), []config.NodeID{nC, nB}, func(at config.NodeID) (rows, rows, rows) {
			n := newRow(at, testS0)
			return rows{seedA, seedB, n}, rows{seedA}, rows{seedB, n}
		}},
		{"insert lowercase goes to B by byte order", insertOp("abc"), []config.NodeID{nC, nB}, func(at config.NodeID) (rows, rows, rows) {
			n := newRow(at, "abc")
			return rows{seedA, seedB, n}, rows{seedA}, rows{seedB, n}
		}},
		{"update within A", updateOp(1, "BBB"), []config.NodeID{nC, nA}, func(config.NodeID) (rows, rows, rows) {
			return rows{"1|99|-|-|BBB", seedB}, rows{"1|99|-|-|BBB"}, rows{seedB}
		}},
		{"move A to B", updateOp(1, "XXX"), []config.NodeID{nC, nA, nB}, func(config.NodeID) (rows, rows, rows) {
			return rows{"1|99|-|-|XXX", seedB}, nil, rows{"1|99|-|-|XXX", seedB}
		}},
		{"move B to A", updateOp(2, "BBB"), []config.NodeID{nC, nA, nB}, func(config.NodeID) (rows, rows, rows) {
			return rows{seedA, "2|99|-|-|BBB"}, rows{seedA, "2|99|-|-|BBB"}, nil
		}},
		{"delete from A", deleteOp(1), []config.NodeID{nC, nA}, func(config.NodeID) (rows, rows, rows) {
			return rows{seedB}, nil, rows{seedB}
		}},
		{"delete from B", deleteOp(2), []config.NodeID{nC, nB}, func(config.NodeID) (rows, rows, rows) {
			return rows{seedA}, rows{seedA}, nil
		}},
	}

	for _, tc := range tests {
		for _, at := range config.AllNodes {
			t.Run(tc.name+"/at "+at.Name(), func(t *testing.T) {
				cl := newCluster(t)
				var orig *int64
				if tc.op.Row != nil {
					id := tc.op.Row.StopID
					orig = &id
				}

				res, err := cl.coordinate(testCtx(t), at, tc.op, 0)
				if err != nil {
					t.Fatalf("Coordinate: %v", err)
				}
				if res.Decision != DecisionCommit || len(res.Down) != 0 || !slices.Equal(res.Participants, tc.parts) {
					t.Errorf("result = %+v, want commit by %v with none down", res, tc.parts)
				}
				if orig != nil && tc.op.Row.StopID != *orig {
					t.Errorf("caller's row was modified: stop_id %d", tc.op.Row.StopID)
				}
				if tc.op.Kind == fragmentation.OpInsert {
					if want := testIDBase + fragmentation.NodeInsertOffset(at); res.Row == nil || res.Row.StopID != want {
						t.Errorf("result row = %+v, want stop_id %d", res.Row, want)
					}
				}
				cl.waitResolved(config.AllNodes...)
				cRows, aRows, bRows := tc.want(at)
				cl.wantRows(nC, cRows...)
				cl.wantRows(nA, aRows...)
				cl.wantRows(nB, bRows...)
				cl.checkLogged(at, res)
				for _, id := range config.AllNodes {
					if got := cl.repl(id); len(got) != 0 {
						t.Errorf("replication log on %s with no node down = %v", id.Name(), got)
					}
					// N* never sends itself HTTP requests; non-participants get nothing.
					if id == at || !slices.Contains(tc.parts, id) {
						if n := len(cl.received(id, "prepare")) + len(cl.received(id, "commit")); n != 0 {
							t.Errorf("%s received %d 2PC requests, want none", id.Name(), n)
						}
					}
				}
			})
		}
	}
}

func TestCoordinatePrepareOrderAndLog(t *testing.T) {
	c := newCluster(t)
	var mu sync.Mutex
	var events []string
	for _, id := range []config.NodeID{nA, nB} {
		c.setHook(id, "prepare", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
			// C (the coordinator) and earlier nodes must already be prepared.
			var gid, state string
			err := c.nodes[nC].pool.QueryRow(r.Context(), `SELECT gid, state FROM twopc_log`).Scan(&gid, &state)
			var n int
			err2 := c.nodes[nC].pool.QueryRow(r.Context(),
				`SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()`).Scan(&n)
			mu.Lock()
			events = append(events, fmt.Sprintf("%s prepare: log=%s C prepared=%d err=%v", id.Name(), state, n, errors.Join(err, err2)))
			mu.Unlock()
			next.ServeHTTP(w, r)
		})
		c.setHook(id, "commit", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
			var state string
			err := c.nodes[nC].pool.QueryRow(r.Context(), `SELECT state FROM twopc_log`).Scan(&state)
			if err != nil || state != string(StateCommit) && state != string(StateDone) {
				t.Errorf("COMMIT sent to %s while log = %q (err %v)", id.Name(), state, err)
			}
			next.ServeHTTP(w, r)
		})
	}

	if _, err := c.coordinate(testCtx(t), nC, updateOp(1, "XXX"), 0); err != nil {
		t.Fatalf("Coordinate: %v", err)
	}
	c.waitResolved(config.AllNodes...)

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"A prepare: log=started C prepared=1 err=<nil>",
		"B prepare: log=started C prepared=1 err=<nil>",
	}
	if !slices.Equal(events, want) {
		t.Errorf("events = %q, want %q", events, want)
	}
}

func TestCoordinateWithDownNodes(t *testing.T) {
	type rows = []string
	tests := []struct {
		name   string
		at     config.NodeID
		down   []config.NodeID
		op     fragmentation.Op
		active []config.NodeID
		// Expected rows of the active nodes and their replication logs
		// (without the gid).
		rows map[config.NodeID]rows
		repl map[config.NodeID]rows
	}{
		{
			"insert with A down", nC, []config.NodeID{nA}, insertOp("BBB"), []config.NodeID{nC},
			map[config.NodeID]rows{nC: {seedA, seedB, "301|99|-|-|BBB"}},
			map[config.NodeID]rows{nC: {"site2 upsert 301 BBB"}},
		},
		{
			"delete with B down", nA, []config.NodeID{nB}, deleteOp(2), []config.NodeID{nC},
			map[config.NodeID]rows{nC: {seedA}},
			map[config.NodeID]rows{nC: {"site3 delete 2 -"}},
		},
		{
			"move with old leaf down", nC, []config.NodeID{nA}, updateOp(1, "XXX"), []config.NodeID{nC, nB},
			map[config.NodeID]rows{nC: {"1|99|-|-|XXX", seedB}, nB: {"1|99|-|-|XXX", seedB}},
			map[config.NodeID]rows{nC: {"site2 delete 1 -"}},
		},
		{
			"move with new leaf down", nC, []config.NodeID{nB}, updateOp(1, "XXX"), []config.NodeID{nC, nA},
			map[config.NodeID]rows{nC: {"1|99|-|-|XXX", seedB}, nA: nil},
			map[config.NodeID]rows{nC: {"site3 upsert 1 XXX"}},
		},
		{
			"move with both leaves down", nC, []config.NodeID{nA, nB}, updateOp(1, "XXX"), []config.NodeID{nC},
			map[config.NodeID]rows{nC: {"1|99|-|-|XXX", seedB}},
			map[config.NodeID]rows{nC: {"site2 delete 1 -", "site3 upsert 1 XXX"}},
		},
		{
			"insert with C down", nA, []config.NodeID{nC}, insertOp("BBB"), []config.NodeID{nA},
			map[config.NodeID]rows{nA: {seedA, "302|99|-|-|BBB"}},
			map[config.NodeID]rows{nA: {"site1 upsert 302 BBB"}},
		},
		{
			"update with C down, coordinator outside P(q)", nB, []config.NodeID{nC}, updateOp(1, "BBB"), []config.NodeID{nA},
			map[config.NodeID]rows{nA: {"1|99|-|-|BBB"}},
			map[config.NodeID]rows{nA: {"site1 upsert 1 BBB"}},
		},
		{
			"delete with C down", nB, []config.NodeID{nC}, deleteOp(2), []config.NodeID{nB},
			map[config.NodeID]rows{nB: nil},
			map[config.NodeID]rows{nB: {"site1 delete 2 -"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			for _, id := range tc.down {
				c.nodes[id].unhealthy.Store(true)
			}

			res, err := c.coordinate(testCtx(t), tc.at, tc.op, 0)
			if err != nil {
				t.Fatalf("Coordinate: %v", err)
			}
			if res.Decision != DecisionCommit || !slices.Equal(res.Participants, tc.active) || !slices.Equal(res.Down, tc.down) {
				t.Errorf("result = %+v, want commit, participants %v, down %v", res, tc.active, tc.down)
			}
			c.waitResolved(config.AllNodes...)
			c.checkLogged(tc.at, res)

			for _, id := range tc.active {
				c.wantRows(id, tc.rows[id]...)
			}
			for _, id := range config.AllNodes {
				var want []string
				for _, e := range tc.repl[id] {
					want = append(want, res.GID+" "+e)
				}
				if got := c.repl(id); !slices.Equal(got, want) {
					t.Errorf("replication log on %s = %q, want %q", id.Name(), got, want)
				}
			}
			// Down nodes are never contacted after the health check.
			for _, id := range tc.down {
				if n := len(c.received(id, "prepare")) + len(c.received(id, "commit")) + len(c.received(id, "abort")); n != 0 {
					t.Errorf("down node %s received %d 2PC requests", id.Name(), n)
				}
			}
			// Every PREPARE carries D.
			for _, id := range tc.active {
				for _, body := range c.received(id, "prepare") {
					req := decodeInto[PrepareRequest](t, body)
					if len(req.Down) != len(tc.down) {
						t.Errorf("PREPARE to %s has down = %v, want %v", id.Name(), req.Down, tc.down)
					}
				}
			}
		})
	}
}

func TestCoordinateUnavailable(t *testing.T) {
	c := newCluster(t)
	tests := []struct {
		name string
		at   config.NodeID
		down []config.NodeID
		op   fragmentation.Op
	}{
		{"insert, C and owner down", nB, []config.NodeID{nC, nA}, insertOp("BBB")},
		{"update, C and owner down", nB, []config.NodeID{nC, nA}, updateOp(1, "BBB")},
		{"delete, C and owner down", nA, []config.NodeID{nC, nB}, deleteOp(2)},
		{"move while C down", nA, []config.NodeID{nC}, updateOp(1, "XXX")},
		{"move while C and new leaf down", nA, []config.NodeID{nC, nB}, updateOp(1, "XXX")},
		{"move with C down, coordinator is new leaf", nB, []config.NodeID{nC}, updateOp(1, "XXX")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range config.AllNodes {
				c.nodes[id].unhealthy.Store(slices.Contains(tc.down, id))
			}
			res, err := c.coordinate(testCtx(t), tc.at, tc.op, 0)
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("Coordinate = %+v, %v; want ErrUnavailable", res, err)
			}
			c.wantUnchanged()
			for _, id := range config.AllNodes {
				if got := c.logEntries(id); len(got) != 0 {
					t.Errorf("coordinator log on %s = %v, want nothing logged", id.Name(), got)
				}
				if got := c.prepared(id); len(got) != 0 {
					t.Errorf("prepared on %s = %v", id.Name(), got)
				}
				if n := len(c.received(id, "prepare")); n != 0 {
					t.Errorf("%s received %d PREPAREs", id.Name(), n)
				}
			}
		})
	}
}

func TestCoordinateFailsBeforeLogging(t *testing.T) {
	c := newCluster(t)

	t.Run("update of a row that doesn't exist", func(t *testing.T) {
		if _, err := c.coordinate(testCtx(t), nC, updateOp(404, "AAA"), 0); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("err = %v, want the reader's error", err)
		}
	})
	t.Run("insert without row", func(t *testing.T) {
		op := fragmentation.Op{Kind: fragmentation.OpInsert}
		if _, err := c.coordinate(testCtx(t), nC, op, 0); err == nil {
			t.Error("no error")
		}
	})
	t.Run("context already cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.coordinate(ctx, nC, deleteOp(1), 0); err == nil {
			t.Error("no error")
		}
	})
	c.wantUnchanged()
	if got := c.logEntries(nC); len(got) != 0 {
		t.Errorf("coordinator log = %v, want empty", got)
	}
}

func TestCoordinateNotBootstrapped(t *testing.T) {
	c := newCluster(t)
	// Removed before anything could cache it.
	c.exec(nC, `DELETE FROM ddbms_meta`)
	if _, err := c.coordinate(testCtx(t), nC, deleteOp(1), 0); !errors.Is(err, fragmentation.ErrNotBootstrapped) {
		t.Errorf("err = %v, want ErrNotBootstrapped", err)
	}
	c.wantUnchanged()
	if got := c.logEntries(nC); len(got) != 0 {
		t.Errorf("coordinator log = %v, want empty", got)
	}
}

func TestCoordinateNoVoteAbortsEverywhere(t *testing.T) {
	tests := []struct {
		name   string
		at     config.NodeID // the coordinator, whose own requests aren't seen
		op     fragmentation.Op
		setup  func(c *cluster)
		voter  string
		reason string
		// PREPARE counts expected at A and B: the first NO stops Phase 1.
		prepA, prepB int
	}{
		{
			"C refuses first", nB, updateOp(1, "XXX"),
			func(c *cluster) { c.setHook(nC, "prepare", voteNo("scripted")) },
			"C", "scripted", 0, 0,
		},
		{
			"A has a missing row", nC, updateOp(1, "XXX"),
			func(c *cluster) { c.exec(nA, `DELETE FROM stop`) },
			"A", "missing row", 1, 0,
		},
		{
			"B votes last with a duplicate key", nC, updateOp(1, "XXX"),
			func(c *cluster) { c.exec(nB, `INSERT INTO stop VALUES (1, 1, NULL, NULL, 'XXX')`) },
			"B", "duplicate key", 1, 1,
		},
		{
			"B is catching up", nC, updateOp(1, "XXX"),
			func(c *cluster) { c.nodes[nB].ready.Store(false) },
			"B", ErrNotReady.Error(), 1, 1,
		},
		{
			"B passes health but drops PREPARE", nC, updateOp(1, "XXX"),
			func(c *cluster) {
				c.setHook(nB, "prepare", func(http.ResponseWriter, *http.Request, http.Handler) {
					panic(http.ErrAbortHandler)
				})
			},
			"B", "", 1, 1,
		},
		{
			"B answers an unexpected status", nC, updateOp(1, "XXX"),
			func(c *cluster) {
				c.setHook(nB, "prepare", func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
					w.WriteHeader(http.StatusBadGateway)
				})
			},
			"B", "status 502", 1, 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			tc.setup(c)
			before := map[config.NodeID][]string{}
			for _, id := range config.AllNodes {
				before[id] = c.rows(id)
			}

			res, err := c.coordinate(testCtx(t), tc.at, tc.op, 0)
			if !errors.Is(err, ErrAborted) {
				t.Fatalf("Coordinate = %+v, %v; want ErrAborted", res, err)
			}
			if !strings.Contains(err.Error(), tc.voter+" voted NO") || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("err = %q, want voter %s and reason %q", err, tc.voter, tc.reason)
			}
			// All acks arrive on the first try, so done is logged before returning.
			if got := c.logEntries(tc.at); len(got) != 1 || !strings.HasSuffix(got[0], " done site1,site2,site3") {
				t.Errorf("coordinator log = %v, want one done entry for all three", got)
			}
			for _, id := range config.AllNodes {
				if got := c.prepared(id); len(got) != 0 {
					t.Errorf("prepared on %s = %v", id.Name(), got)
				}
				c.wantRows(id, before[id]...)
				if n := len(c.received(id, "commit")); n != 0 {
					t.Errorf("%s received COMMIT", id.Name())
				}
			}
			if a, b := len(c.received(nA, "prepare")), len(c.received(nB, "prepare")); a != tc.prepA || b != tc.prepB {
				t.Errorf("PREPAREs at A, B = %d, %d; want %d, %d", a, b, tc.prepA, tc.prepB)
			}
			// ABORT goes to every active participant, prepared or not.
			for _, id := range config.AllNodes {
				if n := len(c.received(id, "abort")); id != tc.at && n != 1 {
					t.Errorf("ABORTs at %s = %d, want 1", id.Name(), n)
				}
			}
		})
	}
}

// voteNo is a hook that refuses PREPARE.
func voteNo(reason string) hook {
	return func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"vote":"NO","reason":%q}`, reason)
	}
}

func TestCoordinateAbortDiscardsReplicationLog(t *testing.T) {
	c := newCluster(t)
	c.nodes[nA].unhealthy.Store(true)
	c.setHook(nB, "prepare", voteNo("scripted"))

	if _, err := c.coordinate(testCtx(t), nC, updateOp(1, "XXX"), 0); !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if got := c.repl(nC); len(got) != 0 {
		t.Errorf("replication log after abort = %v", got)
	}
	if n := len(c.received(nA, "abort")); n != 0 {
		t.Errorf("down node received ABORT")
	}
	c.wantRows(nC, seedA, seedB)
}

func TestCoordinateHold(t *testing.T) {
	c := newCluster(t)
	const hold = 2 * time.Second
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := c.nodes[nC].coord.Coordinate(testCtx(t), updateOp(1, "XXX"), int(hold.Milliseconds()))
		done <- err
	}()

	allPrepared := func() bool {
		return len(c.prepared(nC)) == 1 && len(c.prepared(nA)) == 1 && len(c.prepared(nB)) == 1
	}
	if !eventually(t, hold, allPrepared) {
		t.Fatal("participants were not all prepared during the hold")
	}
	if got := c.logEntries(nC); len(got) != 1 || !strings.Contains(got[0], " started ") {
		t.Errorf("log during hold = %v, want started", got)
	}
	c.wantUnchanged()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Coordinate: %v", err)
		}
	case <-time.After(waitTimeout):
		t.Fatal("Coordinate did not return")
	}
	if d := time.Since(start); d < hold {
		t.Errorf("returned after %v, want at least %v", d, hold)
	}
	c.waitResolved(config.AllNodes...)
	c.wantRows(nC, "1|99|-|-|XXX", seedB)
}

func TestCoordinateCallerCancelsAfterLogging(t *testing.T) {
	// A is remote and C local: neither may be affected by the caller leaving.
	for _, at := range []config.NodeID{nC, nB} {
		t.Run("at "+at.Name(), func(t *testing.T) {
			c := newCluster(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.setHook(nA, "prepare", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				cancel()
				time.Sleep(100 * time.Millisecond) // let a leaked cancellation propagate
				next.ServeHTTP(w, r)
			})

			res, err := c.coordinate(ctx, at, updateOp(1, "BBB"), 100)
			if err != nil {
				t.Fatalf("Coordinate: %v", err)
			}
			if ctx.Err() == nil {
				t.Fatal("the context was never cancelled")
			}
			c.waitResolved(config.AllNodes...)
			c.wantRows(nC, "1|99|-|-|BBB", seedB)
			c.wantRows(nA, "1|99|-|-|BBB")
			c.checkLogged(at, res)
		})
	}
}
