package replication

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/testutil"
)

type logRow struct {
	Gid     string
	Dest    string
	Op      string
	StopID  int64
	Payload *string
}

func logRows(t *testing.T, pool *pgxpool.Pool) []logRow {
	t.Helper()
	rows, err := pool.Query(testCtx(t),
		"SELECT gid, dest, op, stop_id, payload::text FROM replication_log ORDER BY seq")
	if err != nil {
		t.Fatalf("query log: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[logRow])
	if err != nil {
		t.Fatalf("collect log: %v", err)
	}
	return got
}

func begin(t *testing.T, pool *pgxpool.Pool) *concurrency.LocalTx {
	t.Helper()
	tx, err := concurrency.Begin(testCtx(t), pool)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(tx.Rollback) // no-op once prepared
	return tx
}

func insertOp(id int64, station string) fragmentation.Op {
	return fragmentation.Op{
		Kind:   fragmentation.OpInsert,
		StopID: id,
		Row:    &ddbms.Row{StopID: id, RdtID: 7, StationCode: station},
	}
}

// With nobody to log for, the transaction (nil here) must not be touched, so
// replication_log is not locked.
func TestLogForDownNothingToLog(t *testing.T) {
	op := insertOp(1, "ASD")
	tests := []struct {
		name string
		self config.NodeID
		down map[config.NodeID]fragmentation.Op
	}{
		{"nobody down", config.Central, nil},
		{"empty down set", config.LeafA, map[config.NodeID]fragmentation.Op{}},
		{"leaf A does not log for leaf B", config.LeafA, map[config.NodeID]fragmentation.Op{config.LeafB: op}},
		{"leaf B does not log for leaf A", config.LeafB, map[config.NodeID]fragmentation.Op{config.LeafA: op}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := LogForDown(testCtx(t), nil, tc.self, "site1-1", tc.down, nil); err != nil {
				t.Fatalf("LogForDown: %v", err)
			}
		})
	}
}

func TestLogForDownWhoLogsForWhom(t *testing.T) {
	op := insertOp(10, "ASD")
	both := func(a, b config.NodeID) map[config.NodeID]fragmentation.Op {
		return map[config.NodeID]fragmentation.Op{a: op, b: op}
	}
	tests := []struct {
		name string
		self config.NodeID
		down map[config.NodeID]fragmentation.Op
		want []string
	}{
		{"C logs for down A", config.Central, map[config.NodeID]fragmentation.Op{config.LeafA: op}, []string{"site2"}},
		{"C logs for down B", config.Central, map[config.NodeID]fragmentation.Op{config.LeafB: op}, []string{"site3"}},
		{"C logs for both leaves", config.Central, both(config.LeafA, config.LeafB), []string{"site2", "site3"}},
		{"A logs only for C", config.LeafA, both(config.Central, config.LeafB), []string{"site1"}},
		{"B logs only for C", config.LeafB, both(config.Central, config.LeafA), []string{"site1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := testutil.NewDB(t)
			gid := testutil.GID("site1")
			img := image(10, 7, "ASD")
			tx := begin(t, pool)
			if err := LogForDown(testCtx(t), tx, tc.self, gid, tc.down, img); err != nil {
				t.Fatalf("LogForDown: %v", err)
			}
			if err := tx.Prepare(testCtx(t), gid); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if err := concurrency.CommitPrepared(testCtx(t), pool, gid); err != nil {
				t.Fatalf("commit: %v", err)
			}
			got := logRows(t, pool)
			if len(got) != len(tc.want) {
				t.Fatalf("log has %d entries, want one for each of %v", len(got), tc.want)
			}
			for i, r := range got {
				if r.Gid != gid || r.Dest != tc.want[i] || r.Op != "upsert" || r.StopID != 10 || r.Payload == nil {
					t.Errorf("entry %d = %+v, want upsert of stop 10 for %s with gid %s", i, r, tc.want[i], gid)
				}
			}
		})
	}
}

// A move across s0 gives each down leaf its own operation: a delete with a NULL
// payload for one, an upsert of the image for the other.
func TestLogForDownOpAndPayload(t *testing.T) {
	pool := testutil.NewDB(t)
	gid := testutil.GID("site1")
	row := &ddbms.Row{StopID: 5, RdtID: 7, StationCode: "UT"}
	down := map[config.NodeID]fragmentation.Op{
		config.LeafA: {Kind: fragmentation.OpDelete, StopID: 5},
		config.LeafB: {Kind: fragmentation.OpInsert, StopID: 5, Row: row},
	}
	img := image(5, 7, "UT")

	tx := begin(t, pool)
	if err := LogForDown(testCtx(t), tx, config.Central, gid, down, img); err != nil {
		t.Fatalf("LogForDown: %v", err)
	}
	// An update is logged as an upsert too.
	update := map[config.NodeID]fragmentation.Op{config.LeafB: {Kind: fragmentation.OpUpdate, StopID: 5, Row: row}}
	if err := LogForDown(testCtx(t), tx, config.Central, gid, update, img); err != nil {
		t.Fatalf("LogForDown update: %v", err)
	}
	if err := tx.Prepare(testCtx(t), gid); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := concurrency.CommitPrepared(testCtx(t), pool, gid); err != nil {
		t.Fatalf("commit: %v", err)
	}

	got := logRows(t, pool)
	if len(got) != 3 {
		t.Fatalf("log = %+v, want 3 entries", got)
	}
	if got[0].Dest != "site2" || got[0].Op != "delete" || got[0].Payload != nil {
		t.Errorf("entry for A = %+v, want delete with NULL payload", got[0])
	}
	for _, r := range got[1:] {
		if r.Dest != "site3" || r.Op != "upsert" || r.Payload == nil {
			t.Errorf("entry for B = %+v, want upsert with payload", r)
			continue
		}
		var gotImg, wantImg map[string]any
		if err := json.Unmarshal([]byte(*r.Payload), &gotImg); err != nil {
			t.Fatalf("payload: %v", err)
		}
		if err := json.Unmarshal(img, &wantImg); err != nil {
			t.Fatalf("image: %v", err)
		}
		if len(gotImg) != len(wantImg) {
			t.Errorf("payload = %v, want %v", gotImg, wantImg)
		}
		for k, v := range wantImg {
			if gotImg[k] != v {
				t.Errorf("payload[%s] = %v, want %v", k, gotImg[k], v)
			}
		}
	}
}

func TestLogForDownFollowsPreparedTransaction(t *testing.T) {
	for _, commit := range []bool{true, false} {
		name := "rollback"
		if commit {
			name = "commit"
		}
		t.Run(name, func(t *testing.T) {
			pool := testutil.NewDB(t)
			ctx := testCtx(t)
			gid := testutil.GID("site1")
			op := insertOp(3, "ASD")

			tx := begin(t, pool)
			img, err := tx.Apply(ctx, op)
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			down := map[config.NodeID]fragmentation.Op{config.LeafA: op}
			if err := LogForDown(ctx, tx, config.Central, gid, down, img); err != nil {
				t.Fatalf("LogForDown: %v", err)
			}
			if err := tx.Prepare(ctx, gid); err != nil {
				t.Fatalf("prepare: %v", err)
			}

			// Prepared: invisible, and readers of the log are not blocked.
			readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			entries, err := Page(readCtx, pool, config.LeafA, 0)
			if err != nil || len(entries) != 0 {
				t.Fatalf("Page while prepared = %v, %v; want empty, nil", entries, err)
			}

			resolve, want := concurrency.RollbackPrepared, 0
			if commit {
				resolve, want = concurrency.CommitPrepared, 1
			}
			if err := resolve(ctx, pool, gid); err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got := len(logRows(t, pool)); got != want {
				t.Errorf("log entries = %d, want %d", got, want)
			}
			if got := stopCount(t, pool); got != int64(want) {
				t.Errorf("stop rows = %d, want %d", got, want)
			}
		})
	}
}

// A second writer must not get a seq until the first has resolved, or a reader
// could move past a late commit.
func TestLogForDownSeqFollowsCommitOrder(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testCtx(t)
	first, second := testutil.GID("site1"), testutil.GID("site1")
	down := map[config.NodeID]fragmentation.Op{config.LeafA: insertOp(1, "ASD")}

	tx1 := begin(t, pool)
	if err := LogForDown(ctx, tx1, config.Central, first, down, image(1, 7, "ASD")); err != nil {
		t.Fatalf("first LogForDown: %v", err)
	}
	if err := tx1.Prepare(ctx, first); err != nil {
		t.Fatalf("prepare first: %v", err)
	}

	tx2 := begin(t, pool)
	done := make(chan error, 1)
	go func() {
		err := LogForDown(ctx, tx2, config.Central, second, down, image(1, 8, "ASD"))
		if err == nil {
			err = tx2.Prepare(ctx, second)
		}
		done <- err
	}()

	select {
	case err := <-done:
		t.Fatalf("second writer finished (err=%v) while the first was only prepared", err)
	case <-time.After(500 * time.Millisecond):
	}

	if err := concurrency.CommitPrepared(ctx, pool, first); err != nil {
		t.Fatalf("commit first: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second writer: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second writer still blocked after the first committed")
	}
	if err := concurrency.CommitPrepared(ctx, pool, second); err != nil {
		t.Fatalf("commit second: %v", err)
	}

	got := logRows(t, pool) // ordered by seq
	if len(got) != 2 || got[0].Gid != first || got[1].Gid != second {
		t.Fatalf("log in seq order = %+v, want %s then %s", got, first, second)
	}
}
