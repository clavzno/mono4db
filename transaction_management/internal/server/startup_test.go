package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/replication"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/testutil"
)

// within runs f and fails the test if it takes longer than d.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

// eventually polls cond until it holds or d passes.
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

// checkDone waits for query to count want log entries. It does not stop the
// test, and explains the known way for it to fail.
func checkDone(t *testing.T, pool *pgxpool.Pool, want int, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := count(t, pool, query, args...)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%d entries logged done, want %d, although every participant acknowledged", got, want)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// fakePeer is another node: it answers 2PC decisions, status and log requests.
type fakePeer struct {
	*httptest.Server
	down atomic.Bool // answer 503 to everything

	mu        sync.Mutex
	decisions []string // "commit <gid>" and "abort <gid>"
	status    map[string]twopc.State
	entries   []replication.Entry
	logCalls  int
}

func newFakePeer(t *testing.T) *fakePeer {
	t.Helper()
	p := &fakePeer{status: map[string]twopc.State{}}
	mux := http.NewServeMux()
	for _, action := range []string{"commit", "abort"} {
		mux.HandleFunc("POST /internal/2pc/"+action, func(w http.ResponseWriter, r *http.Request) {
			var req twopc.FinishRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			p.decisions = append(p.decisions, action+" "+req.GID)
		})
	}
	mux.HandleFunc("GET /internal/2pc/status/{gid}", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		state, ok := p.status[r.PathValue("gid")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]twopc.State{"state": state})
	})
	mux.HandleFunc("GET /internal/log", func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		page := []replication.Entry{}
		for _, e := range p.entries {
			if e.Seq > after {
				page = append(page, e)
			}
		}
		_ = json.NewEncoder(w).Encode(page)
	})
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/log" {
			p.mu.Lock()
			p.logCalls++
			p.mu.Unlock()
		}
		if p.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakePeer) logRequests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.logCalls
}

func (p *fakePeer) received() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.decisions)
}

func (p *fakePeer) addUpsert(seq, stopID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{"stop_id": stopID, "rdt_id": 1, "station_code": "AAA"})
	p.entries = append(p.entries, replication.Entry{
		Seq: seq, Op: replication.EntryUpsert, StopID: stopID, Payload: payload,
	})
}

// start runs s.Run in the background. The returned stop cancels it and checks
// that it returns promptly. It is also called when the test ends, before the
// database is dropped.
func start(t *testing.T, s *Server) (stop func(), done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); s.Run(ctx) }()
	stop = func() {
		t.Helper()
		cancel()
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("Run did not return within 3s of cancel")
		}
	}
	t.Cleanup(stop)
	return stop, finished
}

func TestRetry(t *testing.T) {
	t.Run("succeeds at once", func(t *testing.T) {
		calls := 0
		var ok bool
		within(t, startupRetry/2, "retry", func() {
			ok = retry(context.Background(), "step", func() error { calls++; return nil })
		})
		if !ok || calls != 1 {
			t.Errorf("ok=%v calls=%d, want true after 1 call", ok, calls)
		}
	})

	t.Run("retries until success", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		calls := 0
		begin := time.Now()
		ok := retry(ctx, "step", func() error {
			if calls++; calls < 3 {
				return errors.New("not yet")
			}
			return nil
		})
		if !ok || calls != 3 {
			t.Errorf("ok=%v calls=%d, want true after 3 calls", ok, calls)
		}
		if d := time.Since(begin); d < 2*startupRetry {
			t.Errorf("3 attempts took %v, want a pause of %v between them", d, startupRetry)
		}
	})

	t.Run("cancel while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var ok bool
		within(t, startupRetry/2, "retry", func() {
			ok = retry(ctx, "step", func() error {
				time.AfterFunc(50*time.Millisecond, cancel)
				return errors.New("never")
			})
		})
		if ok {
			t.Error("retry reported success after cancel")
		}
	})

	t.Run("already cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var ok bool
		within(t, startupRetry/2, "retry", func() {
			ok = retry(ctx, "step", func() error { return errors.New("never") })
		})
		if ok {
			t.Error("retry reported success with a cancelled context")
		}
	})
}

// Not parallel: it redirects the global logger, so it must run while the
// parallel tests are paused.
func TestRetryLogging(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	errs := []error{fragmentation.ErrNotBootstrapped, errors.New("boom"), errors.New("boom"), nil}
	calls := 0
	if !retry(ctx, "step", func() error { calls++; return errs[calls-1] }) {
		t.Fatal("retry did not succeed")
	}
	if n := strings.Count(buf.String(), "step: boom"); n != 1 {
		t.Errorf("repeated error logged %d times, want 1:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), fragmentation.ErrNotBootstrapped.Error()) {
		t.Errorf("waiting for bootstrap should not be logged:\n%s", buf.String())
	}
}

func TestRunWaitsForBootstrap(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	central := newFakePeer(t)
	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{config.Central: central.URL}), pool)
	stop, done := start(t, s)

	select {
	case <-done:
		t.Fatal("Run returned before the node was bootstrapped")
	case <-time.After(startupRetry + startupRetry/2):
	}
	if s.node.Ready.Load() {
		t.Fatal("ready before bootstrap")
	}
	if n := central.logRequests(); n != 0 {
		t.Errorf("pulled the log %d times before bootstrap", n)
	}

	bootstrap(t, pool, config.LeafA)
	eventually(t, 5*time.Second, "ready after bootstrap", s.node.Ready.Load)
	checkHealth(t, s, http.StatusOK, "up", true, true)
	stop()
}

func TestRunCancelWhileWaitingForBootstrap(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	s := New(testConfig(t, config.LeafA, nil), pool)
	stop, _ := start(t, s)
	time.Sleep(200 * time.Millisecond)
	stop()
	if s.node.Ready.Load() {
		t.Error("ready after being cancelled before bootstrap")
	}
}

func TestRunCancelWithDatabaseDown(t *testing.T) {
	t.Parallel()
	s := New(testConfig(t, config.Central, nil), downPool(t))
	stop, _ := start(t, s)
	time.Sleep(200 * time.Millisecond)
	stop()
	if s.node.Ready.Load() {
		t.Error("ready with the database down")
	}
}

// The node stays unhealthy until its source answers, applies what it missed,
// and keeps pulling afterwards.
func TestRunCatchesUp(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	central := newFakePeer(t)
	central.addUpsert(1, 41)
	central.addUpsert(2, 42)
	central.down.Store(true)
	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{config.Central: central.URL}), pool)
	stop, _ := start(t, s)

	eventually(t, 5*time.Second, "a pull from C", func() bool { return central.logRequests() > 0 })
	if s.node.Ready.Load() {
		t.Fatal("ready although C has not answered")
	}
	checkHealth(t, s, http.StatusServiceUnavailable, "up", true, false)

	central.down.Store(false)
	eventually(t, 8*time.Second, "ready", s.node.Ready.Load)
	// Both entries must be applied by the time the node reports ready.
	if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id IN (41, 42)`); n != 2 {
		t.Errorf("%d missed rows applied when ready, want 2", n)
	}
	if n := count(t, pool, `SELECT last_seq FROM replication_position WHERE source = 'site1'`); n != 2 {
		t.Errorf("position %d, want 2", n)
	}
	checkHealth(t, s, http.StatusOK, "up", true, true)

	central.addUpsert(3, 43) // logged late, after the node reported healthy
	eventually(t, replication.PullInterval+3*time.Second, "the late entry", func() bool {
		return count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = 43`) == 1
	})
	stop()
}

// C has two sources and must not report ready until both have answered.
func TestRunCentralNeedsBothLeaves(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.Central)
	a, b := newFakePeer(t), newFakePeer(t)
	a.addUpsert(1, 51)
	b.addUpsert(1, 52)
	b.down.Store(true)
	s := New(testConfig(t, config.Central, map[config.NodeID]string{
		config.LeafA: a.URL, config.LeafB: b.URL,
	}), pool)
	stop, _ := start(t, s)

	eventually(t, 5*time.Second, "a pull from B", func() bool { return b.logRequests() > 0 })
	if s.node.Ready.Load() {
		t.Fatal("ready although B has not answered")
	}
	b.down.Store(false)
	eventually(t, 8*time.Second, "ready", s.node.Ready.Load)
	if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id IN (51, 52)`); n != 2 {
		t.Errorf("%d missed rows applied when ready, want 2", n)
	}
	stop()
}

func TestRunCancelDuringCatchUp(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	central := newFakePeer(t)
	central.down.Store(true)
	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{config.Central: central.URL}), pool)
	stop, _ := start(t, s)
	eventually(t, 5*time.Second, "a pull from C", func() bool { return central.logRequests() > 0 })
	stop()
	if s.node.Ready.Load() {
		t.Error("ready after catch-up was cancelled")
	}
}

// Run finishes every coordinator log entry that is not done, contacting only
// the logged participants.
func TestRunRecoversCoordinatorLog(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	central, leafB := newFakePeer(t), newFakePeer(t)

	cases := []struct {
		state    twopc.State
		decision string
		stopID   int64
		rows     int
		gid      string
	}{
		{state: twopc.StateStarted, decision: "abort", stopID: 61, rows: 0},
		{state: twopc.StateAbort, decision: "abort", stopID: 62, rows: 0},
		{state: twopc.StateCommit, decision: "commit", stopID: 63, rows: 1},
	}
	for i := range cases {
		c := &cases[i]
		c.gid = testutil.GID("site2")
		prepareInsert(t, pool, c.gid, c.stopID)
		exec(t, pool, `INSERT INTO twopc_log (gid, participants, state)
			VALUES ($1, '{site1,site2}', $2)`, c.gid, string(c.state))
	}
	finished := testutil.GID("site2")
	exec(t, pool, `INSERT INTO twopc_log (gid, participants, state)
		VALUES ($1, '{site1,site3}', 'done')`, finished)

	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{
		config.Central: central.URL, config.LeafB: leafB.URL,
	}), pool)
	stop, _ := start(t, s)

	eventually(t, 8*time.Second, "ready", s.node.Ready.Load)
	eventually(t, 8*time.Second, "every decision to be delivered", func() bool {
		return len(central.received()) >= len(cases) &&
			count(t, pool, `SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()`) == 0
	})

	got := central.received()
	for _, c := range cases {
		t.Run(string(c.state), func(t *testing.T) {
			if !slices.Contains(got, c.decision+" "+c.gid) {
				t.Errorf("C got %v, want %s %s", got, c.decision, c.gid)
			}
			if n := count(t, pool, preparedCount, c.gid); n != 0 {
				t.Error("own transaction is still prepared")
			}
			if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = $1`, c.stopID); n != c.rows {
				t.Errorf("%d rows for stop %d, want %d", n, c.stopID, c.rows)
			}
		})
	}
	if len(got) != len(cases) {
		t.Errorf("C got %d decisions %v, want %d", len(got), got, len(cases))
	}
	if other := leafB.received(); len(other) != 0 {
		t.Errorf("B is not a participant of any pending entry but got %v", other)
	}
	if n := count(t, pool, `SELECT count(*) FROM twopc_log WHERE state = 'abort' AND gid = $1`, cases[2].gid); n != 0 {
		t.Error("a committed entry was logged as abort")
	}
	checkDone(t, pool, len(cases)+1, `SELECT count(*) FROM twopc_log WHERE state = 'done'`)
	stop()
}

// A participant that is down must not hold up startup; its decision is retried
// until it acknowledges.
func TestRunDownParticipantDoesNotBlockReady(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	central, leafB := newFakePeer(t), newFakePeer(t)
	leafB.down.Store(true)
	gid := testutil.GID("site2")
	exec(t, pool, `INSERT INTO twopc_log (gid, participants, state) VALUES ($1, '{site3}', 'commit')`, gid)
	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{
		config.Central: central.URL, config.LeafB: leafB.URL,
	}), pool)
	stop, _ := start(t, s)

	eventually(t, 8*time.Second, "ready", s.node.Ready.Load)
	if n := count(t, pool, `SELECT count(*) FROM twopc_log WHERE gid = $1 AND state = 'commit'`, gid); n != 1 {
		t.Error("entry must stay 'commit' until the participant acknowledges")
	}

	leafB.down.Store(false) // also lets the recovery goroutine end
	eventually(t, 8*time.Second, "the retried commit", func() bool { return len(leafB.received()) > 0 })
	checkDone(t, pool, 1, `SELECT count(*) FROM twopc_log WHERE gid = $1 AND state = 'done'`, gid)
	if got := leafB.received(); !slices.Equal(got, []string{"commit " + gid}) {
		t.Errorf("B got %v, want one commit of %s", got, gid)
	}
	stop()
}

// Run resolves in-doubt transactions from their coordinator's answer. Those it
// cannot decide yet stay prepared, do not block readiness, and are retried.
func TestRunResolvesInDoubt(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	bootstrap(t, pool, config.LeafA)
	central := newFakePeer(t)
	committed, forgotten, undecided := testutil.GID("site1"), testutil.GID("site1"), testutil.GID("site1")
	central.status[committed] = twopc.StateCommit
	central.status[undecided] = twopc.StateStarted
	prepareInsert(t, pool, committed, 71)
	prepareInsert(t, pool, forgotten, 72)
	prepareInsert(t, pool, undecided, 73)
	s := New(testConfig(t, config.LeafA, map[config.NodeID]string{config.Central: central.URL}), pool)
	stop, _ := start(t, s)

	eventually(t, 8*time.Second, "ready", s.node.Ready.Load)
	if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = 71`); n != 1 {
		t.Error("committed transaction was not committed before ready")
	}
	if n := count(t, pool, preparedCount, forgotten); n != 0 {
		t.Error("transaction unknown to its coordinator was not rolled back")
	}
	if n := count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = 72`); n != 0 {
		t.Error("presumed-abort transaction was committed")
	}
	if n := count(t, pool, preparedCount, undecided); n != 1 {
		t.Fatal("undecided transaction must stay prepared")
	}

	central.mu.Lock()
	central.status[undecided] = twopc.StateCommit
	central.mu.Unlock()
	eventually(t, 8*time.Second, "the retried commit", func() bool {
		return count(t, pool, `SELECT count(*) FROM stop WHERE stop_id = 73`) == 1
	})
	stop()
}
