package replication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/httpx"
	"transaction_management/internal/testutil"
)

// fakeSource serves GET /internal/log from memory and records the requests.
type fakeSource struct {
	mu       sync.Mutex
	entries  []Entry
	failures int // answer this many requests with 500 first
	requests []string
}

func (f *fakeSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if f.failures > 0 {
		f.failures--
		http.Error(w, "not yet", http.StatusInternalServerError)
		return
	}
	var after int64
	_, _ = fmt.Sscan(r.URL.Query().Get("after"), &after)
	page := []Entry{}
	for _, e := range f.entries {
		if e.Seq > after && len(page) < pageSize {
			page = append(page, e)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (f *fakeSource) add(e ...Entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, e...)
}

func (f *fakeSource) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func TestFetchPage(t *testing.T) {
	t.Run("request and decoding", func(t *testing.T) {
		src := &fakeSource{entries: []Entry{upsert(8, 1, 7, "ASD"), {Seq: 9, Op: EntryDelete, StopID: 2}}}
		url := peer(t, src.ServeHTTP)
		p := newPuller(config.LeafA, nil, map[config.NodeID]string{config.Central: url + "/"})

		got, err := p.fetchPage(testCtx(t), config.Central, 7)
		if err != nil {
			t.Fatalf("fetchPage: %v", err)
		}
		if len(got) != 2 || got[0].Seq != 8 || got[0].Op != EntryUpsert || got[1].Op != EntryDelete || got[1].StopID != 2 {
			t.Errorf("entries = %+v", got)
		}
		if want := "GET /internal/log?dest=site2&after=7"; len(src.seen()) != 1 || src.seen()[0] != want {
			t.Errorf("requests = %v, want [%s]", src.seen(), want)
		}
	})

	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{"400", http.StatusBadRequest, "bad", "400"},
		{"500", http.StatusInternalServerError, "boom", "500"},
		{"503", http.StatusServiceUnavailable, "[]", "503"},
		{"bad json", http.StatusOK, "{nope", "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := peer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			p := newPuller(config.LeafA, nil, map[config.NodeID]string{config.Central: url})
			_, err := p.fetchPage(testCtx(t), config.Central, 0)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}

	t.Run("context deadline", func(t *testing.T) {
		release := make(chan struct{})
		url := peer(t, func(http.ResponseWriter, *http.Request) { <-release })
		t.Cleanup(func() { close(release) }) // runs before the server closes
		p := newPuller(config.LeafA, nil, map[config.NodeID]string{config.Central: url})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := p.fetchPage(ctx, config.Central, 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want deadline exceeded", err)
		}
	})

	t.Run("requests have a timeout", func(t *testing.T) {
		if client.Timeout <= 0 {
			t.Fatal("the log client has no timeout")
		}
	})
}

func TestApplyEntry(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testCtx(t)
	seedPosition(t, pool, config.Central)

	apply := func(t *testing.T, e Entry) {
		t.Helper()
		if err := ApplyEntry(ctx, pool, config.Central, e); err != nil {
			t.Fatalf("ApplyEntry(%d): %v", e.Seq, err)
		}
		if got := position(t, pool, config.Central); got != e.Seq {
			t.Fatalf("position = %d, want %d", got, e.Seq)
		}
	}

	t.Run("upsert inserts", func(t *testing.T) {
		apply(t, upsert(1, 100, 7, "ASD"))
		want := `(100,7,"2025-05-01 10:30:00","2025-05-01 10:31:00",ASD)`
		if got := stopText(t, pool, 100); got != want {
			t.Errorf("row = %s, want %s", got, want)
		}
	})
	t.Run("upsert updates every column and sets NULL timestamps", func(t *testing.T) {
		apply(t, Entry{Seq: 2, Op: EntryUpsert, StopID: 100, Payload: json.RawMessage(
			`{"stop_id":100,"rdt_id":8,"arrival_time":null,"departure_time":null,"station_code":"UT"}`)})
		if got, want := stopText(t, pool, 100), `(100,8,,,UT)`; got != want {
			t.Errorf("row = %s, want %s", got, want)
		}
		if n := stopCount(t, pool); n != 1 {
			t.Errorf("rows = %d, want 1", n)
		}
	})
	t.Run("upsert inserts NULL timestamps", func(t *testing.T) {
		apply(t, Entry{Seq: 3, Op: EntryUpsert, StopID: 101, Payload: json.RawMessage(
			`{"stop_id":101,"rdt_id":8,"arrival_time":null,"departure_time":"2025-05-01T10:31:00","station_code":"UT"}`)})
		if got, want := stopText(t, pool, 101), `(101,8,,"2025-05-01 10:31:00",UT)`; got != want {
			t.Errorf("row = %s, want %s", got, want)
		}
	})
	t.Run("delete with a JSON null payload", func(t *testing.T) {
		apply(t, Entry{Seq: 7, Op: EntryDelete, StopID: 100, Payload: json.RawMessage("null")})
		if got := stopText(t, pool, 100); got != "" {
			t.Errorf("row still there: %s", got)
		}
		if stopText(t, pool, 101) == "" {
			t.Error("delete removed another row")
		}
	})
	t.Run("delete of an absent row still advances", func(t *testing.T) {
		apply(t, Entry{Seq: 8, Op: EntryDelete, StopID: 999})
	})
	t.Run("updated_at moves", func(t *testing.T) {
		mustExec(t, pool, "UPDATE replication_position SET updated_at = '2000-01-01'")
		apply(t, upsert(9, 102, 7, "ASD"))
		if !queryOne[bool](t, pool, "SELECT updated_at > '2001-01-01' FROM replication_position") {
			t.Error("updated_at was not set")
		}
	})

	// Nothing below may change the data or the position.
	for _, tc := range []struct {
		name  string
		entry Entry
	}{
		{"unknown op", Entry{Seq: 20, Op: "truncate", StopID: 101}},
		{"empty op", Entry{Seq: 20, StopID: 101}},
		{"upsert without payload", Entry{Seq: 20, Op: EntryUpsert, StopID: 103}},
		{"payload violating NOT NULL", Entry{Seq: 20, Op: EntryUpsert, StopID: 101,
			Payload: json.RawMessage(`{"stop_id":101,"rdt_id":9}`)}},
		// The data statement succeeds and advancing fails the CHECK.
		{"upsert undone when advancing fails", upsert(-1, 104, 7, "ASD")},
		{"delete undone when advancing fails", Entry{Seq: -1, Op: EntryDelete, StopID: 101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := stopText(t, pool, 101)
			if err := ApplyEntry(ctx, pool, config.Central, tc.entry); err == nil {
				t.Fatal("ApplyEntry succeeded, want an error")
			}
			if got := position(t, pool, config.Central); got != 9 {
				t.Errorf("position = %d, want 9", got)
			}
			if got := stopText(t, pool, 101); got != before {
				t.Errorf("row 101 = %q, want %q", got, before)
			}
			if got := stopCount(t, pool); got != 2 {
				t.Errorf("rows = %d, want 2", got)
			}
		})
	}
}

func TestApplyEntryAdvancesOnlyItsSource(t *testing.T) {
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.LeafA, config.LeafB)
	if err := ApplyEntry(testCtx(t), pool, config.LeafB, upsert(4, 1, 7, "UT")); err != nil {
		t.Fatalf("ApplyEntry: %v", err)
	}
	if a, b := position(t, pool, config.LeafA), position(t, pool, config.LeafB); a != 0 || b != 4 {
		t.Fatalf("positions A=%d B=%d, want 0 and 4", a, b)
	}
}

func TestApplyEntryLockTimeout(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	ctx := testCtx(t)
	seedPosition(t, pool, config.Central)
	mustExec(t, pool, "INSERT INTO stop (stop_id, rdt_id, station_code) VALUES (1, 1, 'ASD')")

	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx, "SELECT 1 FROM stop WHERE stop_id = 1 FOR UPDATE"); err != nil {
		t.Fatalf("lock row: %v", err)
	}

	applyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err = ApplyEntry(applyCtx, pool, config.Central, upsert(1, 1, 2, "ASD"))
	if err == nil || !strings.Contains(err.Error(), "55P03") {
		t.Fatalf("err = %v, want lock timeout (55P03)", err)
	}
	if got := position(t, pool, config.Central); got != 0 {
		t.Errorf("position = %d, want 0", got)
	}
}

// End to end against the real HandleLog: several pages are applied in order,
// and the source ends up with an empty log.
func TestPullFromMultiplePages(t *testing.T) {
	source, dest := testutil.NewDB(t), testutil.NewDB(t)
	seedPosition(t, dest, config.Central)

	const total = 2*pageSize + 5
	// Rows 1..total are inserted; the last entry then deletes row 1.
	mustExec(t, source, `INSERT INTO replication_log (gid, dest, op, stop_id, payload)
		SELECT 'site1-1', 'site2', 'upsert', n,
		       jsonb_build_object('stop_id', n, 'rdt_id', n, 'station_code', 'ASD')
		FROM generate_series(1, $1::bigint) n`, total)
	mustExec(t, source, `INSERT INTO replication_log (gid, dest, op, stop_id)
		VALUES ('site1-1', 'site2', 'delete', 1)`)

	var requests atomic.Int64
	h := HandleLog(source)
	url := peer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		h(w, r)
	})
	p := newPuller(config.LeafA, dest, map[config.NodeID]string{config.Central: url})

	if err := p.PullFrom(testCtx(t), config.Central); err != nil {
		t.Fatalf("PullFrom: %v", err)
	}
	if got := stopCount(t, dest); got != total-1 {
		t.Errorf("rows = %d, want %d", got, total-1)
	}
	if got := position(t, dest, config.Central); got != total+1 {
		t.Errorf("position = %d, want %d", got, total+1)
	}
	if got := requests.Load(); got != 4 {
		t.Errorf("requests = %d, want 3 pages and 1 empty page", got)
	}
	eventually(t, 5*time.Second, "the source log to be trimmed", func() bool {
		return len(logSeqs(t, source, config.LeafA)) == 0
	})
}

func TestPullFromResumesAtFailure(t *testing.T) {
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.Central)
	src := &fakeSource{entries: []Entry{
		upsert(1, 1, 7, "ASD"),
		{Seq: 2, Op: "bogus", StopID: 2},
		upsert(3, 3, 7, "ASD"),
	}}
	p := newPuller(config.LeafA, pool, map[config.NodeID]string{config.Central: peer(t, src.ServeHTTP)})

	err := p.PullFrom(testCtx(t), config.Central)
	if err == nil || !strings.Contains(err.Error(), "entry 2") {
		t.Fatalf("err = %v, want failure on entry 2", err)
	}
	if pos, n := position(t, pool, config.Central), stopCount(t, pool); pos != 1 || n != 1 {
		t.Fatalf("position = %d, rows = %d; want 1 and 1 (nothing past the failed entry)", pos, n)
	}

	src.mu.Lock()
	src.entries[1] = upsert(2, 2, 7, "ASD")
	src.requests = nil
	src.mu.Unlock()
	if err := p.PullFrom(testCtx(t), config.Central); err != nil {
		t.Fatalf("second PullFrom: %v", err)
	}
	if pos, n := position(t, pool, config.Central), stopCount(t, pool); pos != 3 || n != 3 {
		t.Errorf("position = %d, rows = %d; want 3 and 3", pos, n)
	}
	want := []string{"GET /internal/log?dest=site2&after=1", "GET /internal/log?dest=site2&after=3"}
	if got := src.seen(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestPullFromMissingPosition(t *testing.T) {
	pool := testutil.NewDB(t)
	src := &fakeSource{entries: []Entry{upsert(1, 1, 7, "ASD")}}
	p := newPuller(config.LeafA, pool, map[config.NodeID]string{config.Central: peer(t, src.ServeHTTP)})

	err := p.PullFrom(testCtx(t), config.Central)
	if err == nil || !strings.Contains(err.Error(), "no replication position for C") {
		t.Fatalf("err = %v, want missing replication position", err)
	}
	// Guessing a position would silently skip or replay entries.
	for _, r := range src.seen() {
		if strings.Contains(r, "/internal/log") {
			t.Errorf("pulled the log without a position: %s", r)
		}
	}
	if n := stopCount(t, pool); n != 0 {
		t.Errorf("rows = %d, want 0", n)
	}
}

// startCatchUp runs CatchUp in the background.
func startCatchUp(ctx context.Context, p *Puller) <-chan error {
	done := make(chan error, 1)
	go func() { done <- p.CatchUp(ctx) }()
	return done
}

func wait(t *testing.T, done <-chan error, d time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		t.Fatalf("CatchUp did not return within %v", d)
		return nil
	}
}

func TestCatchUpRetries(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.Central)
	src := &fakeSource{entries: []Entry{upsert(1, 1, 7, "ASD")}, failures: 1}
	p := newPuller(config.LeafA, pool, map[config.NodeID]string{config.Central: peer(t, src.ServeHTTP)})

	start := time.Now()
	if err := wait(t, startCatchUp(testCtx(t), p), 10*time.Second); err != nil {
		t.Fatalf("CatchUp: %v", err)
	}
	if d := time.Since(start); d < retryInterval {
		t.Errorf("retried after %v, want a pause of %v", d, retryInterval)
	}
	if pos, n := position(t, pool, config.Central), stopCount(t, pool); pos != 1 || n != 1 {
		t.Errorf("position = %d, rows = %d; want 1 and 1", pos, n)
	}
}

// C must drain both leaves, and is not caught up while one of them is down.
func TestCatchUpCentralNeedsEverySource(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.LeafA, config.LeafB)
	a := &fakeSource{entries: []Entry{upsert(5, 1, 7, "ASD")}}
	b := &fakeSource{entries: []Entry{upsert(3, 2, 7, "UT")}, failures: 1}
	p := newPuller(config.Central, pool, map[config.NodeID]string{
		config.LeafA: peer(t, a.ServeHTTP),
		config.LeafB: peer(t, b.ServeHTTP),
	})

	done := startCatchUp(testCtx(t), p)
	eventually(t, 5*time.Second, "B to be asked once", func() bool { return len(b.seen()) >= 1 })
	select {
	case err := <-done:
		t.Fatalf("CatchUp returned (%v) while B had not given an empty page", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := wait(t, done, 10*time.Second); err != nil {
		t.Fatalf("CatchUp: %v", err)
	}
	if pa, pb := position(t, pool, config.LeafA), position(t, pool, config.LeafB); pa != 5 || pb != 3 {
		t.Errorf("positions A=%d B=%d, want 5 and 3", pa, pb)
	}
	if n := stopCount(t, pool); n != 2 {
		t.Errorf("rows = %d, want 2", n)
	}
	for _, r := range append(a.seen(), b.seen()...) {
		if !strings.Contains(r, "dest=site1&") {
			t.Errorf("request %q, want dest=site1", r)
		}
	}
}

func TestCatchUpCancel(t *testing.T) {
	// The database is unreachable, so every attempt fails.
	p := newPuller(config.LeafA, unreachablePool(t), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startCatchUp(ctx, p)

	select {
	case err := <-done:
		t.Fatalf("CatchUp returned %v before being cancelled", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	// Less than retryInterval: cancelling must interrupt the pause.
	if err := wait(t, done, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// startRun runs p.Run and returns a function that cancels it and waits. It is
// also called on cleanup, before the pool closes.
func startRun(t *testing.T, p *Puller, ready *atomic.Bool) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx, ready) }()
	stop = func() {
		t.Helper()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("Run did not stop after cancel")
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestRunStopsOnCancel(t *testing.T) {
	var ready atomic.Bool
	ready.Store(true)
	stop := startRun(t, newPuller(config.LeafA, unreachablePool(t), nil), &ready)
	stop()
	if !ready.Load() {
		t.Error("cancelling cleared ready")
	}
}

func TestRunClearsReadyWhenDatabaseIsDown(t *testing.T) {
	t.Parallel()
	var ready atomic.Bool
	ready.Store(true)
	startRun(t, newPuller(config.LeafA, unreachablePool(t), nil), &ready)
	eventually(t, PullInterval+5*time.Second, "ready to be cleared", func() bool { return !ready.Load() })
}

func TestRunPullsLateEntries(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.Central)
	src := &fakeSource{}
	p := newPuller(config.LeafA, pool, map[config.NodeID]string{config.Central: peer(t, src.ServeHTTP)})

	var ready atomic.Bool
	ready.Store(true)
	stop := startRun(t, p, &ready)
	src.add(upsert(1, 1, 7, "ASD"))

	eventually(t, PullInterval+5*time.Second, "the late entry to be applied", func() bool {
		return position(t, pool, config.Central) == 1
	})
	if n := stopCount(t, pool); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
	if !ready.Load() {
		t.Error("a periodic pull cleared ready")
	}
	stop()
}

func TestRunRestoresReadyOnlyAfterCatchUp(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	seedPosition(t, pool, config.Central)
	src := &fakeSource{entries: []Entry{upsert(1, 1, 7, "ASD")}, failures: 1}
	p := newPuller(config.LeafA, pool, map[config.NodeID]string{config.Central: peer(t, src.ServeHTTP)})

	var ready atomic.Bool
	startRun(t, p, &ready)

	eventually(t, PullInterval+5*time.Second, "the first pull", func() bool { return len(src.seen()) >= 1 })
	if ready.Load() {
		t.Fatal("ready set although the source has not returned an empty page")
	}
	eventually(t, retryInterval+5*time.Second, "ready to be restored", ready.Load)
	if got := position(t, pool, config.Central); got != 1 {
		t.Errorf("position = %d when ready, want 1", got)
	}
}
