package recovery

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/testutil"
)

// doneHint is what an entry that never reaches done violates.
const doneHint = "once every participant acknowledges, the coordinator logs done"

// message is one decision received by a fake participant.
type message struct {
	Action, GID string
	Logged      twopc.State // the coordinator's log when it arrived
}

// node is a fake participant that records the decisions it receives and
// acknowledges them unless it is down.
type node struct {
	url  string
	down atomic.Bool

	mu   sync.Mutex
	msgs []message
}

func newNode(t *testing.T, coordinatorLog *pgxpool.Pool) *node {
	t.Helper()
	n := &node{}
	n.url = newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req twopc.FinishRequest
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		logged, err := readState(coordinatorLog, req.GID)
		if err != nil {
			logged = twopc.State("unreadable: " + err.Error())
		}
		n.mu.Lock()
		n.msgs = append(n.msgs, message{strings.TrimPrefix(r.URL.Path, "/internal/2pc/"), req.GID, logged})
		n.mu.Unlock()
		if n.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}).URL
	return n
}

func (n *node) received() []message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.msgs)
}

// got reports whether the node received action for gid.
func (n *node) got(action, gid string) bool {
	return slices.ContainsFunc(n.received(), func(m message) bool { return m.Action == action && m.GID == gid })
}

// newCoordinator returns the coordinator on C with the given leaves.
func newCoordinator(pool *pgxpool.Pool, a, b *node) *twopc.Coordinator {
	return &twopc.Coordinator{
		Cfg: &config.Config{
			Self: config.Central,
			URLs: map[config.NodeID]string{config.Central: closedURL(), config.LeafA: a.url, config.LeafB: b.url},
		},
		Pool: pool,
	}
}

// loadAndRecover runs the restart procedure and checks that it doesn't block.
func loadAndRecover(t *testing.T, c *twopc.Coordinator) {
	t.Helper()
	pending, err := LoadPending(testCtx(t), c)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		RecoverCoordinator(c, pending)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("RecoverCoordinator did not return at once")
	}
}

func wantDone(t *testing.T, pool *pgxpool.Pool, gids ...string) {
	t.Helper()
	var states map[string]twopc.State
	ok := eventually(waitTimeout, func() bool {
		states = map[string]twopc.State{}
		all := true
		for _, gid := range gids {
			s, err := readState(pool, gid)
			if err != nil {
				t.Fatalf("read state of %s: %v", gid, err)
			}
			states[gid] = s
			all = all && s == twopc.StateDone
		}
		return all
	})
	if !ok {
		t.Errorf("states after every participant acknowledged = %v, want all done; %s", states, doneHint)
	}
}

func TestLoadPending(t *testing.T) {
	pool := testutil.NewDB(t)
	c := &twopc.Coordinator{Pool: pool}

	got, err := LoadPending(testCtx(t), c)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty log: LoadPending = (%v, %v), want nothing", got, err)
	}

	want := []Pending{
		{testutil.GID("site1"), []config.NodeID{config.Central, config.LeafA}, twopc.StateStarted},
		{testutil.GID("site1"), []config.NodeID{config.LeafB}, twopc.StateCommit},
		{testutil.GID("site1"), []config.NodeID{config.Central, config.LeafA, config.LeafB}, twopc.StateAbort},
	}
	for _, p := range want {
		logEntry(t, pool, p.GID, p.State, p.Participants...)
	}
	logEntry(t, pool, testutil.GID("site1"), twopc.StateDone, config.Central)

	got, err = LoadPending(testCtx(t), c)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	byGID := func(a, b Pending) int { return strings.Compare(a.GID, b.GID) }
	slices.SortFunc(got, byGID)
	slices.SortFunc(want, byGID)
	equal := func(a, b Pending) bool {
		return a.GID == b.GID && a.State == b.State && slices.Equal(a.Participants, b.Participants)
	}
	if !slices.EqualFunc(got, want, equal) {
		t.Errorf("LoadPending = %v, want %v", got, want)
	}
}

func TestLoadPendingError(t *testing.T) {
	pool := testutil.NewDB(t)
	if _, err := pool.Exec(testCtx(t), `DROP TABLE twopc_log`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := LoadPending(testCtx(t), &twopc.Coordinator{Pool: pool}); err == nil {
		t.Error("LoadPending succeeded without twopc_log")
	}
}

// started is aborted (and logged so first); abort and commit are re-sent. Only
// the logged participants are contacted, and done entries not at all.
func TestRecoverCoordinatorSendsDecisions(t *testing.T) {
	tests := []struct {
		state      twopc.State
		wantAction string
		wantLogged twopc.State
	}{
		{twopc.StateStarted, "abort", twopc.StateAbort},
		{twopc.StateAbort, "abort", twopc.StateAbort},
		{twopc.StateCommit, "commit", twopc.StateCommit},
	}
	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			pool := testutil.NewDB(t)
			a, b := newNode(t, pool), newNode(t, pool)
			gid, finished := testutil.GID("site1"), testutil.GID("site1")
			logEntry(t, pool, gid, tt.state, config.LeafA)
			logEntry(t, pool, finished, twopc.StateDone, config.LeafA, config.LeafB)

			loadAndRecover(t, newCoordinator(pool, a, b))

			if !eventually(waitTimeout, func() bool { return len(a.received()) > 0 }) {
				t.Fatal("logged participant received nothing")
			}
			// Leave time for any wrong or repeated message to show up.
			time.Sleep(1500 * time.Millisecond)

			want := []message{{tt.wantAction, gid, tt.wantLogged}}
			if got := a.received(); !slices.Equal(got, want) {
				t.Errorf("A received %v, want %v", got, want)
			}
			if got := b.received(); len(got) != 0 {
				t.Errorf("B is not a logged participant but received %v", got)
			}
		})
	}
}

// The coordinator's own prepared transaction is resolved locally.
func TestRecoverCoordinatorResolvesOwnTransaction(t *testing.T) {
	for state, want := range map[twopc.State]string{
		twopc.StateStarted: "rolled back",
		twopc.StateAbort:   "rolled back",
		twopc.StateCommit:  "committed",
	} {
		t.Run(string(state), func(t *testing.T) {
			pool := testutil.NewDB(t)
			a, b := newNode(t, pool), newNode(t, pool)
			gid := testutil.GID("site1")
			prepare(t, pool, gid, 1)
			logEntry(t, pool, gid, state, config.Central)

			loadAndRecover(t, newCoordinator(pool, a, b))

			if !eventually(waitTimeout, func() bool { return outcome(t, pool, gid, 1) != "prepared" }) {
				t.Fatal("transaction is still prepared")
			}
			if got := outcome(t, pool, gid, 1); got != want {
				t.Errorf("transaction is %s, want %s", got, want)
			}
			if n := len(a.received()) + len(b.received()); n != 0 {
				t.Errorf("leaves received %d messages, want 0", n)
			}
		})
	}
}

// A node that is down holds up neither other transactions nor the other
// participants of its own, and is retried until it acknowledges.
func TestRecoverCoordinatorDownNode(t *testing.T) {
	pool := testutil.NewDB(t)
	a, b := newNode(t, pool), newNode(t, pool)
	b.down.Store(true)

	stuck, shared, other := testutil.GID("site1"), testutil.GID("site1"), testutil.GID("site1")
	logEntry(t, pool, stuck, twopc.StateStarted, config.LeafB)
	logEntry(t, pool, shared, twopc.StateCommit, config.LeafA, config.LeafB)
	logEntry(t, pool, other, twopc.StateAbort, config.LeafA)

	loadAndRecover(t, newCoordinator(pool, a, b))

	if !eventually(waitTimeout, func() bool { return a.got("commit", shared) && a.got("abort", other) }) {
		t.Errorf("a down B held up A: A received %v", a.received())
	}
	count := func(gid string) (n int) {
		for _, m := range b.received() {
			if m.GID == gid {
				n++
			}
		}
		return n
	}
	if !eventually(waitTimeout, func() bool { return count(stuck) >= 2 && count(shared) >= 2 }) {
		t.Errorf("down B was not retried: received %v", b.received())
	}
	for gid, want := range map[string]twopc.State{stuck: twopc.StateAbort, shared: twopc.StateCommit} {
		if got, err := readState(pool, gid); err != nil || got != want {
			t.Errorf("%s with an unacknowledged participant: state = %q (%v), want %q", gid, got, err, want)
		}
	}

	// B comes back; every retry stops once it acknowledges.
	b.down.Store(false)
	before := len(b.received())
	if !eventually(waitTimeout, func() bool { return len(b.received()) >= before+2 }) {
		t.Errorf("B did not receive both decisions after recovering: %v", b.received())
	}
	wantDone(t, pool, stuck, shared)
}

// A transaction whose participants are all up finishes while another waits.
func TestRecoverCoordinatorDownNodeDoesNotDelayDone(t *testing.T) {
	pool := testutil.NewDB(t)
	a, b := newNode(t, pool), newNode(t, pool)
	b.down.Store(true)
	// Let B acknowledge before the test ends, so that its retries stop.
	t.Cleanup(func() {
		b.down.Store(false)
		time.Sleep(1200 * time.Millisecond)
	})

	stuck, other := testutil.GID("site1"), testutil.GID("site1")
	logEntry(t, pool, stuck, twopc.StateCommit, config.LeafB)
	logEntry(t, pool, other, twopc.StateCommit, config.LeafA)

	loadAndRecover(t, newCoordinator(pool, a, b))

	wantDone(t, pool, other)
}

func TestRecoverCoordinatorEveryEntryEndsDone(t *testing.T) {
	pool := testutil.NewDB(t)
	a, b := newNode(t, pool), newNode(t, pool)
	c := newCoordinator(pool, a, b)

	var gids []string
	for _, state := range []twopc.State{twopc.StateStarted, twopc.StateAbort, twopc.StateCommit} {
		gid := testutil.GID("site1")
		logEntry(t, pool, gid, state, config.Central, config.LeafA, config.LeafB)
		gids = append(gids, gid)
	}

	loadAndRecover(t, c)

	if !eventually(waitTimeout, func() bool { return len(a.received()) >= 3 && len(b.received()) >= 3 }) {
		t.Fatalf("participants received A=%v B=%v, want 3 each", a.received(), b.received())
	}
	wantDone(t, pool, gids...)

	pending, err := LoadPending(testCtx(t), c)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("still pending after recovery: %v; %s", pending, doneHint)
	}
}
