package recovery

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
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

// reply is a coordinator handler that always answers with status and body.
func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func stateBody(s twopc.State) string { return fmt.Sprintf(`{"state":%q}`, s) }

func TestAskStatus(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantState twopc.State
		wantOK    bool
	}{
		{"200 commit", 200, stateBody(twopc.StateCommit), twopc.StateCommit, true},
		{"200 abort", 200, stateBody(twopc.StateAbort), twopc.StateAbort, true},
		{"200 started", 200, stateBody(twopc.StateStarted), twopc.StateStarted, true},
		{"200 done", 200, stateBody(twopc.StateDone), twopc.StateDone, true},
		{"404 is presumed abort", 404, "no record\n", twopc.StateAbort, true},
		{"200 with bad JSON", 200, "not json", "", false},
		{"201", 201, stateBody(twopc.StateCommit), "", false},
		{"400", 400, "", "", false},
		{"409", 409, "", "", false},
		{"500", 500, "boom", "", false},
		{"503", 503, "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath string
			s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				reply(tt.status, tt.body)(w, r)
			})
			// The trailing slash must not produce a double slash.
			state, ok := askStatus(testCtx(t), s.URL+"/", "site1-42")
			if state != tt.wantState || ok != tt.wantOK {
				t.Errorf("askStatus = (%q, %v), want (%q, %v)", state, ok, tt.wantState, tt.wantOK)
			}
			if gotMethod != http.MethodGet || gotPath != "/internal/2pc/status/site1-42" {
				t.Errorf("request = %s %s, want GET /internal/2pc/status/site1-42", gotMethod, gotPath)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		if state, ok := askStatus(testCtx(t), closedURL(), "site1-1"); ok || state != "" {
			t.Errorf("askStatus = (%q, %v), want unknown", state, ok)
		}
	})

	t.Run("no response before the context ends", func(t *testing.T) {
		release := make(chan struct{})
		s := newServer(t, func(http.ResponseWriter, *http.Request) { <-release })
		defer close(release)

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		if state, ok := askStatus(ctx, s.URL, "site1-1"); ok || state != "" {
			t.Errorf("askStatus = (%q, %v), want unknown", state, ok)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("askStatus ignored the context: took %v", d)
		}
	})
}

// participantCfg is the configuration of leaf A with C at centralURL.
func participantCfg(centralURL string) *config.Config {
	return &config.Config{
		Self: config.LeafA,
		URLs: map[config.NodeID]string{
			config.Central: centralURL,
			config.LeafA:   closedURL(),
			config.LeafB:   closedURL(),
		},
	}
}

func resolve(t *testing.T, pool *pgxpool.Pool, cfg *config.Config) []string {
	t.Helper()
	unresolved, err := ResolveInDoubt(testCtx(t), pool, cfg)
	if err != nil {
		t.Fatalf("ResolveInDoubt: %v", err)
	}
	return unresolved
}

func TestResolveInDoubt(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc // nil: the coordinator is unreachable
		want    string
	}{
		{"commit", reply(200, stateBody(twopc.StateCommit)), "committed"},
		{"abort", reply(200, stateBody(twopc.StateAbort)), "rolled back"},
		{"done", reply(200, stateBody(twopc.StateDone)), "rolled back"},
		{"404", reply(404, "no record"), "rolled back"},
		{"started", reply(200, stateBody(twopc.StateStarted)), "prepared"},
		{"500", reply(500, "boom"), "prepared"},
		{"503", reply(503, ""), "prepared"},
		{"bad JSON", reply(200, "{"), "prepared"},
		{"unreachable", nil, "prepared"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := testutil.NewDB(t)
			url := closedURL()
			if tt.handler != nil {
				url = newServer(t, tt.handler).URL
			}
			gid := testutil.GID("site1")
			prepare(t, pool, gid, 1)

			unresolved := resolve(t, pool, participantCfg(url))

			if got := outcome(t, pool, gid, 1); got != tt.want {
				t.Errorf("transaction is %s, want %s", got, tt.want)
			}
			var wantUnresolved []string
			if tt.want == "prepared" {
				wantUnresolved = []string{gid}
			}
			if !slices.Equal(unresolved, wantUnresolved) {
				t.Errorf("unresolved = %v, want %v", unresolved, wantUnresolved)
			}
		})
	}
}

// A 200 that carries no recognised state is not a decision. Only commit, abort,
// done and 404 allow a participant to act.
func TestResolveInDoubtUnrecognisedStateStaysPrepared(t *testing.T) {
	for name, body := range map[string]string{
		"empty object":  `{}`,
		"unknown state": `{"state":"preparing"}`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := testutil.NewDB(t)
			gid := testutil.GID("site1")
			prepare(t, pool, gid, 1)

			unresolved := resolve(t, pool, participantCfg(newServer(t, reply(200, body)).URL))

			if got := outcome(t, pool, gid, 1); got != "prepared" {
				t.Errorf("transaction is %s after the coordinator answered 200 %s, want prepared: "+
					"a node in doubt never decides on its own", got, body)
			}
			if !slices.Equal(unresolved, []string{gid}) {
				t.Errorf("unresolved = %v, want [%s]", unresolved, gid)
			}
		})
	}
}

// Each gid goes to the coordinator named by its prefix, and one that can't be
// reached doesn't stop the others from being resolved.
func TestResolveInDoubtRoutesByPrefix(t *testing.T) {
	pool := testutil.NewDB(t)

	var mu sync.Mutex
	var asked []string
	central := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		reply(200, stateBody(twopc.StateCommit))(w, r)
	})
	cfg := participantCfg(central.URL) // B is unreachable

	fromC, fromB := testutil.GID("site1"), testutil.GID("site3")
	prepare(t, pool, fromB, 1)
	prepare(t, pool, fromC, 2)

	unresolved := resolve(t, pool, cfg)

	if got := outcome(t, pool, fromC, 2); got != "committed" {
		t.Errorf("C's transaction is %s, want committed", got)
	}
	if got := outcome(t, pool, fromB, 1); got != "prepared" {
		t.Errorf("B's transaction is %s, want prepared", got)
	}
	if !slices.Equal(unresolved, []string{fromB}) {
		t.Errorf("unresolved = %v, want [%s]", unresolved, fromB)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"/internal/2pc/status/" + fromC}; !slices.Equal(asked, want) {
		t.Errorf("C was asked %v, want %v", asked, want)
	}
}

func TestResolveInDoubtSkipsOwnAndInvalidSiteGIDs(t *testing.T) {
	pool := testutil.NewDB(t)

	var requests atomic.Int32
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		reply(404, "")(w, r)
	})
	cfg := &config.Config{
		Self: config.LeafA,
		URLs: map[config.NodeID]string{config.Central: s.URL, config.LeafA: s.URL, config.LeafB: s.URL},
	}

	gids := []string{
		testutil.GID(string(config.LeafA)),
		testutil.GID("site9"),
		fmt.Sprintf("foreign%d", rand.Int64()),
	}
	ctx := testCtx(t)
	for i, gid := range gids {
		// Raw SQL: concurrency refuses to prepare gids of this shape.
		sql := fmt.Sprintf(`BEGIN; INSERT INTO stop (stop_id, rdt_id, station_code) VALUES (%d, 1, 'X'); PREPARE TRANSACTION '%s'`, i+1, gid)
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("prepare %s: %v", gid, err)
		}
	}

	if unresolved := resolve(t, pool, cfg); len(unresolved) != 0 {
		t.Errorf("unresolved = %v, want none", unresolved)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d status requests, want 0", n)
	}
	for i, gid := range gids {
		if got := outcome(t, pool, gid, int64(i+1)); got != "prepared" {
			t.Errorf("%s is %s, want prepared", gid, got)
		}
	}
}

// Prepared transactions of another database on the same server are not ours.
func TestResolveInDoubtIgnoresOtherDatabases(t *testing.T) {
	mine, other := testutil.NewDB(t), testutil.NewDB(t)
	gid := testutil.GID("site1")
	prepare(t, other, gid, 1)

	var requests atomic.Int32
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		reply(404, "")(w, r)
	})

	if unresolved := resolve(t, mine, participantCfg(s.URL)); len(unresolved) != 0 {
		t.Errorf("unresolved = %v, want none", unresolved)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d status requests, want 0", n)
	}
	if got := outcome(t, other, gid, 1); got != "prepared" {
		t.Errorf("other database's transaction is %s, want prepared", got)
	}
}

// A gid that can't be acted on is reported, both as unresolved and as an error.
func TestResolveInDoubtReportsResolveFailure(t *testing.T) {
	pool := testutil.NewDB(t)
	gid := fmt.Sprintf("site1-x%d", rand.Int64())
	if _, err := pool.Exec(testCtx(t), fmt.Sprintf(`BEGIN; PREPARE TRANSACTION '%s'`, gid)); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	s := newServer(t, reply(200, stateBody(twopc.StateCommit)))

	unresolved, err := ResolveInDoubt(testCtx(t), pool, participantCfg(s.URL))
	if err == nil || !strings.Contains(err.Error(), gid) {
		t.Errorf("err = %v, want an error naming %s", err, gid)
	}
	if !slices.Equal(unresolved, []string{gid}) {
		t.Errorf("unresolved = %v, want [%s]", unresolved, gid)
	}
}

// startRetry runs RetryInDoubt and returns its cancel and a channel closed
// when it returns.
func startRetry(t *testing.T, pool *pgxpool.Pool, cfg *config.Config) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RetryInDoubt(ctx, pool, cfg)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waitTimeout):
			t.Error("RetryInDoubt did not stop")
		}
	})
	return cancel, done
}

func TestRetryInDoubtResolvesLater(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)

	var requests atomic.Int32
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		state := twopc.StateCommit
		if requests.Add(1) == 1 {
			state = twopc.StateStarted
		}
		reply(200, stateBody(state))(w, r)
	})
	gid := testutil.GID("site1")
	prepare(t, pool, gid, 1)

	startRetry(t, pool, participantCfg(s.URL))

	if !eventually(2*RetryInterval+waitTimeout, func() bool { return outcome(t, pool, gid, 1) == "committed" }) {
		t.Fatalf("transaction is %s after %d status requests, want committed", outcome(t, pool, gid, 1), requests.Load())
	}
	if n := requests.Load(); n < 2 {
		t.Errorf("%d status requests, want at least 2", n)
	}
}

func TestRetryInDoubtStopsOnCancel(t *testing.T) {
	t.Parallel()
	pool := testutil.NewDB(t)
	cancel, done := startRetry(t, pool, participantCfg(closedURL()))

	select {
	case <-done:
		t.Fatal("RetryInDoubt returned before cancel")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RetryInDoubt did not return after cancel")
	}
}
