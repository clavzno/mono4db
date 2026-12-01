package replication

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/testutil"
)

func getLog(t *testing.T, h http.HandlerFunc, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/internal/log?"+query, nil).WithContext(testCtx(t))
	h(rec, req)
	return rec
}

func seqsOf(entries []Entry) []int64 {
	seqs := []int64{}
	for _, e := range entries {
		seqs = append(seqs, e.Seq)
	}
	return seqs
}

func TestHandleLogValidation(t *testing.T) {
	h := HandleLog(nil) // invalid requests must not reach the database
	tests := []struct{ name, query string }{
		{"nothing", ""},
		{"missing dest", "after=0"},
		{"unknown dest", "dest=site4&after=0"},
		{"node name instead of id", "dest=A&after=0"},
		{"missing after", "dest=site2"},
		{"empty after", "dest=site2&after="},
		{"non-numeric after", "dest=site2&after=abc"},
		{"fractional after", "dest=site2&after=1.5"},
		{"negative after", "dest=site2&after=-1"},
		{"overflowing after", "dest=site2&after=9223372036854775808"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if rec := getLog(t, h, tc.query); rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 (body %q)", rec.Code, rec.Body)
			}
		})
	}
}

func TestHandleLogDatabaseError(t *testing.T) {
	rec := getLog(t, HandleLog(unreachablePool(t)), "dest=site2&after=0")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestEntryJSON(t *testing.T) {
	data, err := json.Marshal(Entry{Seq: 4, Op: EntryDelete, StopID: 9})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if want := `{"seq":4,"op":"delete","stop_id":9,"payload":null}`; string(data) != want {
		t.Errorf("delete entry = %s, want %s", data, want)
	}
}

func TestPage(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testCtx(t)

	t.Run("empty is non-nil", func(t *testing.T) {
		got, err := Page(ctx, pool, config.LeafA, 0)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("Page = %#v, %v; want empty non-nil slice", got, err)
		}
		rec := getLog(t, HandleLog(pool), "dest=site2&after=0")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("response = %d %q, want 200 []", rec.Code, rec.Body)
		}
	})

	// Inserted out of order to check that Page sorts.
	appendLog(t, pool, config.LeafA,
		upsert(30, 3, 7, "ASD"),
		Entry{Seq: 10, Op: EntryDelete, StopID: 1},
		upsert(20, 2, 7, "ASD"))
	appendLog(t, pool, config.LeafB, upsert(15, 4, 7, "UT"))

	t.Run("ordered, filtered by dest and strictly after", func(t *testing.T) {
		for _, tc := range []struct {
			after int64
			want  []int64
		}{
			{0, []int64{10, 20, 30}},
			{10, []int64{20, 30}},
			{25, []int64{30}},
			{30, []int64{}},
		} {
			got, err := Page(ctx, pool, config.LeafA, tc.after)
			if err != nil {
				t.Fatalf("Page(after=%d): %v", tc.after, err)
			}
			if !reflect.DeepEqual(seqsOf(got), tc.want) {
				t.Errorf("Page(after=%d) seqs = %v, want %v", tc.after, seqsOf(got), tc.want)
			}
		}
	})

	t.Run("fields survive the database", func(t *testing.T) {
		got, err := Page(ctx, pool, config.LeafA, 0)
		if err != nil || len(got) != 3 {
			t.Fatalf("Page = %v, %v", got, err)
		}
		if got[0].Op != EntryDelete || got[0].StopID != 1 || got[0].Payload != nil {
			t.Errorf("delete entry = %+v, want nil payload", got[0])
		}
		var row map[string]any
		if err := json.Unmarshal(got[1].Payload, &row); err != nil {
			t.Fatalf("payload: %v", err)
		}
		if got[1].Op != EntryUpsert || got[1].StopID != 2 || row["station_code"] != "ASD" {
			t.Errorf("upsert entry = %+v", got[1])
		}
	})
}

func TestPageSizeLimit(t *testing.T) {
	pool := testutil.NewDB(t)
	mustExec(t, pool, `INSERT INTO replication_log (seq, gid, dest, op, stop_id)
		SELECT n, 'site1-1', 'site2', 'delete', n FROM generate_series(1, $1::bigint) n`, pageSize+3)

	first, err := Page(testCtx(t), pool, config.LeafA, 0)
	if err != nil {
		t.Fatalf("Page: %v", err)
	}
	if len(first) != pageSize || first[0].Seq != 1 || first[pageSize-1].Seq != pageSize {
		t.Fatalf("first page has %d entries, want seq 1..%d", len(first), pageSize)
	}
	rest, err := Page(testCtx(t), pool, config.LeafA, pageSize)
	if err != nil {
		t.Fatalf("Page: %v", err)
	}
	want := []int64{pageSize + 1, pageSize + 2, pageSize + 3}
	if !reflect.DeepEqual(seqsOf(rest), want) {
		t.Fatalf("second page = %v, want %v", seqsOf(rest), want)
	}
}

func TestHandleLogTrimsAcknowledged(t *testing.T) {
	pool := testutil.NewDB(t)
	for seq := int64(1); seq <= 4; seq++ {
		appendLog(t, pool, config.LeafA, upsert(seq, seq, 7, "ASD"))
	}
	appendLog(t, pool, config.LeafB, upsert(5, 5, 7, "UT"))
	appendLog(t, pool, config.Central, upsert(6, 6, 7, "UT"))
	h := HandleLog(pool)

	// The same request twice returns the same entries.
	for i := range 2 {
		rec := getLog(t, h, "dest=site2&after=2")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		var got []Entry
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if !reflect.DeepEqual(seqsOf(got), []int64{3, 4}) {
			t.Fatalf("request %d: seqs = %v, want [3 4]", i+1, seqsOf(got))
		}
		eventually(t, 5*time.Second, "entries 1 and 2 to be trimmed", func() bool {
			return reflect.DeepEqual(logSeqs(t, pool, config.LeafA), []int64{3, 4})
		})
	}

	// Another destination's entries survive, however high after is.
	getLog(t, h, "dest=site2&after=100")
	eventually(t, 5*time.Second, "all of A's entries to be trimmed", func() bool {
		return len(logSeqs(t, pool, config.LeafA)) == 0
	})
	if got := logSeqs(t, pool, config.LeafB); !reflect.DeepEqual(got, []int64{5}) {
		t.Errorf("B's log = %v, want [5]", got)
	}
	if got := logSeqs(t, pool, config.Central); !reflect.DeepEqual(got, []int64{6}) {
		t.Errorf("C's log = %v, want [6]", got)
	}
}

// A prepared transaction can hold the EXCLUSIVE lock indefinitely. The log must
// still be served, and trimming must give up.
func TestTrimGivesUpWhileLocked(t *testing.T) {
	pool := testutil.NewDB(t)
	appendLog(t, pool, config.LeafA, upsert(1, 1, 7, "ASD"), upsert(2, 2, 7, "ASD"))

	ctx := testCtx(t)
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx, queryLockLog); err != nil {
		t.Fatalf("lock: %v", err)
	}

	start := time.Now()
	rec := getLog(t, HandleLog(pool), "dest=site2&after=1")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"seq":2`) {
		t.Fatalf("response while locked = %d %s", rec.Code, rec.Body)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("serving the log took %v while locked, want no wait", d)
	}

	done := make(chan struct{})
	start = time.Now()
	go func() { defer close(done); trim(pool, config.LeafA, 1) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("trim did not give up while the table was locked")
	}
	if d := time.Since(start); d >= trimTimeout {
		t.Errorf("trim gave up after %v, want the %s lock_timeout", d, trimLockTimeout)
	}

	// Wait for HandleLog's own trim to give up too before unlocking.
	eventually(t, 5*time.Second, "trims to stop waiting for the lock", func() bool {
		return queryOne[int64](t, pool, `SELECT count(*) FROM pg_locks
			WHERE NOT granted AND relation = 'replication_log'::regclass`) == 0
	})
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if got := logSeqs(t, pool, config.LeafA); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("log after abandoned trim = %v, want [1 2]", got)
	}

	// The next pull tries again.
	trim(pool, config.LeafA, 1)
	if got := logSeqs(t, pool, config.LeafA); !reflect.DeepEqual(got, []int64{2}) {
		t.Fatalf("log after retried trim = %v, want [2]", got)
	}
}
