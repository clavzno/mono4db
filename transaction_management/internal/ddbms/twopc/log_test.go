package twopc

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/testutil"
)

// flaky fails the first n requests with 500, then runs the real handler.
func flaky(n int32, seen *atomic.Int32) hook {
	return func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if seen.Add(1) <= n {
			http.Error(w, "scripted failure", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r)
	}
}

func (c *cluster) wantDone(at config.NodeID, gid string) {
	c.t.Helper()
	if !eventually(c.t, doneTimeout, func() bool { return c.logState(at, gid) == StateDone }) {
		c.t.Errorf("log state of %s = %q, want done. %s", gid, c.logState(at, gid), doneBug)
	}
}

func TestLogReachesDone(t *testing.T) {
	// One case per place the coordinator can be relative to P(q).
	for _, at := range []config.NodeID{nC, nB} {
		t.Run("commit at "+at.Name(), func(t *testing.T) {
			c := newCluster(t)
			res, err := c.coordinate(testCtx(t), at, updateOp(1, "BBB"), 0)
			if err != nil {
				t.Fatalf("Coordinate: %v", err)
			}
			c.waitResolved(config.AllNodes...)
			c.wantDone(at, res.GID)
		})
	}
}

func TestCommitIsRetriedUntilAcknowledged(t *testing.T) {
	c := newCluster(t)
	var seen atomic.Int32
	release := make(chan struct{})
	c.setHook(nA, "commit", func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		seen.Add(1)
		select {
		case <-release:
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "not yet", http.StatusInternalServerError)
		}
	})

	res, err := c.coordinate(testCtx(t), nC, updateOp(1, "BBB"), 0)
	if err != nil {
		t.Fatalf("Coordinate must succeed once commit is logged: %v", err)
	}
	if !eventually(t, waitTimeout, func() bool { return seen.Load() >= 2 }) {
		t.Fatalf("COMMIT was sent %d times, want retries", seen.Load())
	}
	if s := c.logState(nC, res.GID); s != StateCommit {
		t.Errorf("log state while A has not acknowledged = %q, want commit", s)
	}
	if got := c.prepared(nA); !slices.Equal(got, []string{res.GID}) {
		t.Errorf("prepared on A = %v", got)
	}
	close(release)
	c.waitResolved(config.AllNodes...)
	c.wantRows(nA, "1|99|-|-|BBB")
	c.wantDone(nC, res.GID)
}

func TestAbortIsRetriedUntilAcknowledged(t *testing.T) {
	c := newCluster(t)
	var seen atomic.Int32
	c.setHook(nA, "abort", flaky(2, &seen))
	c.setHook(nB, "prepare", voteNo("scripted"))

	_, err := c.coordinate(testCtx(t), nC, updateOp(1, "XXX"), 0)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	entries := c.logEntries(nC)
	if len(entries) != 1 {
		t.Fatalf("log = %v", entries)
	}
	gid, _, _ := strings.Cut(entries[0], " ")
	if s := c.logState(nC, gid); s != StateAbort {
		t.Errorf("log state before every ACK = %q, want abort", s)
	}
	c.waitResolved(config.AllNodes...)
	if n := seen.Load(); n < 3 {
		t.Errorf("ABORTs at A = %d, want at least 3", n)
	}
	c.wantUnchanged()
	c.wantDone(nC, gid)
}

// logged prepares an update on C and A and records gid in C's log in state s
// ("" for no record), as Coordinate would have left it.
func (c *cluster) logged(s State) (gid string, active []config.NodeID) {
	c.t.Helper()
	gid = testutil.GID("site1")
	active = []config.NodeID{nC, nA}
	// C prepares directly, as its own coordinator; A is prepared over HTTP.
	req := PrepareRequest{GID: gid, Op: updateOp(1, "BBB")}
	if err := c.nodes[nC].part.Prepare(testCtx(c.t), req); err != nil {
		c.t.Fatalf("prepare on C: %v", err)
	}
	c.wantVote(nA, req, "")
	if s != "" {
		c.exec(nC, `INSERT INTO twopc_log (gid, participants, state) VALUES ($1, '{site1,site2}', $2)`, gid, string(s))
	}
	return gid, active
}

// start runs fn in the background and returns a channel closed when it returns.
func start(fn func()) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		fn()
	}()
	return ch
}

func wantReturn(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(doneTimeout):
		t.Errorf("%s did not return within %v of the last ACK. %s", what, doneTimeout, doneBug)
	}
}

func TestFinishAll(t *testing.T) {
	for _, d := range []Decision{DecisionCommit, DecisionAbort} {
		t.Run(string(d), func(t *testing.T) {
			c := newCluster(t)
			gid, active := c.logged(State(d))
			var seen atomic.Int32
			c.setHook(nA, string(d), flaky(2, &seen))

			began := time.Now()
			ch := start(func() { c.nodes[nC].coord.FinishAll(gid, active, d) })

			select {
			case <-ch:
				if seen.Load() < 3 {
					t.Fatalf("returned after %d attempts at A, before its ACK", seen.Load())
				}
			case <-time.After(retryInterval):
			}
			c.waitResolved(nC, nA)
			if elapsed := time.Since(began); elapsed < 2*retryInterval {
				t.Errorf("two retries took %v, want a pause of %v between them", elapsed, retryInterval)
			}
			want := seedA
			if d == DecisionCommit {
				want = "1|99|-|-|BBB"
			}
			c.wantRows(nA, want)
			if n := seen.Load(); n != 3 {
				t.Errorf("attempts at A = %d, want 3", n)
			}
			wantReturn(t, ch, "FinishAll")
			c.wantDone(nC, gid)
		})
	}
}

func TestSettle(t *testing.T) {
	tests := []struct {
		name   string
		state  State
		commit bool
	}{
		{"started aborts", StateStarted, false},
		{"abort aborts", StateAbort, false},
		{"commit commits", StateCommit, true},
		{"no record aborts", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			gid, active := c.logged(tc.state)

			ch := start(func() { c.nodes[nC].coord.settle(gid, active) })
			c.waitResolved(nC, nA)

			cWant, aWant := []string{seedA, seedB}, []string{seedA}
			wrong := "commit"
			if tc.commit {
				cWant, aWant = []string{"1|99|-|-|BBB", seedB}, []string{"1|99|-|-|BBB"}
				wrong = "abort"
			}
			c.wantRows(nC, cWant...)
			c.wantRows(nA, aWant...)
			if n := len(c.received(nA, wrong)); n != 0 {
				t.Errorf("A received %d %s requests", n, wrong)
			}
			wantReturn(t, ch, "settle")
			if tc.state == "" {
				if got := c.logEntries(nC); len(got) != 0 {
					t.Errorf("log = %v, want still no record", got)
				}
				return
			}
			c.wantDone(nC, gid)
		})
	}
}

func TestSettleWaitsUntilLogIsReadable(t *testing.T) {
	c := newCluster(t)
	gid, active := c.logged(StateStarted)
	c.exec(nC, `ALTER TABLE twopc_log RENAME TO twopc_log_hidden`)

	ch := start(func() { c.nodes[nC].coord.settle(gid, active) })
	select {
	case <-ch:
		t.Error("settle returned without reading the log")
	case <-time.After(retryInterval + retryInterval/2):
	}
	if len(c.prepared(nC)) != 1 || len(c.prepared(nA)) != 1 {
		t.Error("settle decided without reading the log")
	}

	c.exec(nC, `ALTER TABLE twopc_log_hidden RENAME TO twopc_log`)
	wantReturn(t, ch, "settle")
	c.waitResolved(nC, nA)
	c.wantDone(nC, gid)
}

func TestCoordinateDecisionNotLoggable(t *testing.T) {
	c := newCluster(t)
	c.exec(nC, `
		CREATE FUNCTION refuse_commit() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'scripted log failure'; END $$;
		CREATE TRIGGER refuse_commit BEFORE UPDATE ON twopc_log
		FOR EACH ROW WHEN (NEW.state = 'commit') EXECUTE FUNCTION refuse_commit()`)

	res, err := c.coordinate(testCtx(t), nC, updateOp(1, "BBB"), 0)
	if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("Coordinate = %+v, %v; want an outcome-unknown error", res, err)
	}
	if res.Decision != "" {
		t.Errorf("decision = %q, want none", res.Decision)
	}
	// The log still says started, so the transaction must be aborted.
	c.waitResolved(config.AllNodes...)
	c.wantUnchanged()
	if n := len(c.received(nA, "commit")); n != 0 {
		t.Error("COMMIT was sent without a logged decision")
	}
	if !eventually(t, waitTimeout, func() bool {
		got := c.logEntries(nC)
		return len(got) == 1 && strings.Contains(got[0], " done ")
	}) {
		t.Errorf("log = %v, want done", c.logEntries(nC))
	}
}
