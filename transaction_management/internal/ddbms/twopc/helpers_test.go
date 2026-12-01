package twopc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/testutil"
)

const (
	testS0     = "M"
	testIDBase = int64(300)

	// waitTimeout bounds every wait for background work. Phase 2 retries once
	// per retryInterval, so this allows several retries.
	waitTimeout = 8 * time.Second

	// doneTimeout bounds the wait for what follows the last ACK at once.
	doneTimeout = 3 * time.Second

	// maxClusters bounds the clusters alive at once, to stay well under the
	// test server's connection limit.
	maxClusters = 4

	// doneBug explains the failure of every "done" assertion.
	doneBug = "docs/ddbms.md: once every participant acknowledges, N* logs done"
)

// The rows every node starts with: seedA belongs to leaf A, seedB to leaf B.
const (
	seedA = "1|10|-|-|AAA"
	seedB = "2|20|-|-|ZZZ"
)

// hook can replace a node's answer to a 2PC request. next runs the real handler.
type hook func(w http.ResponseWriter, r *http.Request, next http.Handler)

type request struct {
	node   config.NodeID
	action string
	body   []byte
}

var clusterSlots = make(chan struct{}, maxClusters)

type testNode struct {
	id        config.NodeID
	pool      *pgxpool.Pool
	ready     atomic.Bool
	unhealthy atomic.Bool
	part      *Participant
	coord     *Coordinator
}

// cluster is three bootstrapped nodes, each with its own database and an
// httptest server for its peers.
//
// The databases share one PostgreSQL server, where prepared transaction ids are
// global, so two nodes can't prepare the same gid as real nodes do. Every 2PC
// request that arrives over HTTP therefore has its gid replaced by a per-node
// alias (see alias). The coordinator's own participant, called directly, keeps
// the real gid. prepared and repl translate aliases back.
type cluster struct {
	t     *testing.T
	nodes map[config.NodeID]*testNode
	urls  map[config.NodeID]string

	mu      sync.Mutex
	hooks   map[string]hook
	reqs    []request
	aliases map[string]string // alias -> real gid
}

// It marks t parallel; call it at most once per test.
func newCluster(t *testing.T) *cluster {
	t.Helper()
	if os.Getenv("TEST_DB_URL") != "" {
		t.Parallel()
		clusterSlots <- struct{}{}
		t.Cleanup(func() { <-clusterSlots }) // runs after the databases are dropped
	}
	c := &cluster{
		t:     t,
		nodes: map[config.NodeID]*testNode{},
		urls:  map[config.NodeID]string{},
		hooks: map[string]hook{},

		aliases: map[string]string{},
	}
	ctx := testCtx(t)
	for _, id := range config.AllNodes {
		n := &testNode{id: id, pool: testutil.NewDB(t)}
		n.ready.Store(true)
		meta := fragmentation.Metadata{S0: testS0, IDBase: testIDBase, IsBootstrapped: true}
		if err := fragmentation.ApplyMetadata(ctx, n.pool, id, meta); err != nil {
			t.Fatalf("apply metadata on %s: %v", id, err)
		}
		n.part = &Participant{Self: id, Pool: n.pool, Ready: &n.ready}
		c.nodes[id] = n
	}
	c.exec(config.Central, `INSERT INTO stop VALUES (1, 10, NULL, NULL, 'AAA'), (2, 20, NULL, NULL, 'ZZZ')`)
	c.exec(config.LeafA, `INSERT INTO stop VALUES (1, 10, NULL, NULL, 'AAA')`)
	c.exec(config.LeafB, `INSERT INTO stop VALUES (2, 20, NULL, NULL, 'ZZZ')`)

	for _, id := range config.AllNodes {
		n := c.nodes[id]
		mux := http.NewServeMux()
		n.part.Register(mux)
		mux.HandleFunc("GET /internal/health", func(w http.ResponseWriter, _ *http.Request) {
			if n.unhealthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		})
		srv := httptest.NewServer(c.intercept(id, mux))
		t.Cleanup(srv.Close)
		c.urls[id] = srv.URL
	}
	for _, id := range config.AllNodes {
		n := c.nodes[id]
		n.coord = &Coordinator{
			Cfg:   &config.Config{Self: id, URLs: c.urls},
			Pool:  n.pool,
			Local: n.part,
			Read:  c,
		}
	}
	return c
}

// intercept records each 2PC request and applies the hook set for it.
func (c *cluster) intercept(id config.NodeID, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		action, ok := strings.CutPrefix(r.URL.Path, "/internal/2pc/")
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		forwarded := c.alias(id, body)
		r.Body = io.NopCloser(bytes.NewReader(forwarded))
		r.ContentLength = int64(len(forwarded))
		c.mu.Lock()
		c.reqs = append(c.reqs, request{id, action, body})
		h := c.hooks[string(id)+"/"+action]
		c.mu.Unlock()
		if h != nil {
			h(w, r, next)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var gidSyntax = regexp.MustCompile(`^site[123]-[0-9]+$`)

// alias rewrites the gid in a request body for node id. Bodies without a
// well-formed gid are passed on unchanged.
func (c *cluster) alias(id config.NodeID, body []byte) []byte {
	var m map[string]json.RawMessage
	var gid string
	if json.Unmarshal(body, &m) != nil || json.Unmarshal(m["gid"], &gid) != nil || !gidSyntax.MatchString(gid) {
		return body
	}
	alias := gid + strconv.FormatInt(fragmentation.NodeInsertOffset(id), 10)
	c.mu.Lock()
	c.aliases[alias] = gid
	c.mu.Unlock()
	m["gid"], _ = json.Marshal(alias)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

func (c *cluster) realGID(gid string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if real, ok := c.aliases[gid]; ok {
		return real
	}
	return gid
}

func (c *cluster) setHook(id config.NodeID, action string, h hook) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hooks[string(id)+"/"+action] = h
}

// received returns the 2PC requests node got for action.
func (c *cluster) received(id config.NodeID, action string) [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out [][]byte
	for _, r := range c.reqs {
		if r.node == id && r.action == action {
			out = append(out, r.body)
		}
	}
	return out
}

// Get implements Reader by looking for the row on every node.
func (c *cluster) Get(ctx context.Context, stopID int64) (*ddbms.Row, error) {
	for _, id := range config.AllNodes {
		var r ddbms.Row
		err := c.nodes[id].pool.QueryRow(ctx, `
			SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
			FROM stop WHERE stop_id = $1`, stopID).
			Scan(&r.StopID, &r.RdtID, &r.ArrivalTime, &r.DepartureTime, &r.StationCode)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &r, nil
	}
	return nil, pgx.ErrNoRows
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// coordinate runs Coordinate on node at, failing the test if it hangs.
func (c *cluster) coordinate(ctx context.Context, at config.NodeID, op fragmentation.Op, holdMS int) (Result, error) {
	c.t.Helper()
	type out struct {
		res Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		res, err := c.nodes[at].coord.Coordinate(ctx, op, holdMS)
		ch <- out{res, err}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-time.After(20 * time.Second):
		c.t.Fatal("Coordinate did not return within 20s")
		return Result{}, nil
	}
}

func (c *cluster) exec(id config.NodeID, sql string, args ...any) {
	c.t.Helper()
	if _, err := c.nodes[id].pool.Exec(testCtx(c.t), sql, args...); err != nil {
		c.t.Fatalf("exec on %s: %v", id, err)
	}
}

func (c *cluster) strings(id config.NodeID, sql string, args ...any) []string {
	c.t.Helper()
	rows, err := c.nodes[id].pool.Query(testCtx(c.t), sql, args...)
	if err != nil {
		c.t.Fatalf("query on %s: %v", id, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		c.t.Fatalf("collect on %s: %v", id, err)
	}
	return out
}

func (c *cluster) rows(id config.NodeID) []string {
	c.t.Helper()
	return c.strings(id, `
		SELECT concat_ws('|', stop_id, rdt_id, coalesce(arrival_time::text, '-'),
			coalesce(departure_time::text, '-'), station_code)
		FROM stop ORDER BY stop_id`)
}

func (c *cluster) wantRows(id config.NodeID, want ...string) {
	c.t.Helper()
	if got := c.rows(id); !slices.Equal(got, want) {
		c.t.Errorf("rows on %s = %q, want %q", id.Name(), got, want)
	}
}

func (c *cluster) wantUnchanged() {
	c.t.Helper()
	c.wantRows(config.Central, seedA, seedB)
	c.wantRows(config.LeafA, seedA)
	c.wantRows(config.LeafB, seedB)
}

func (c *cluster) prepared(id config.NodeID) []string {
	c.t.Helper()
	gids := c.strings(id, `SELECT gid FROM pg_prepared_xacts WHERE database = current_database()`)
	for i := range gids {
		gids[i] = c.realGID(gids[i])
	}
	return gids
}

// repl lists a node's replication log as "gid dest op stop_id station_code".
func (c *cluster) repl(id config.NodeID) []string {
	c.t.Helper()
	entries := c.strings(id, `
		SELECT concat_ws(' ', gid, dest, op, stop_id, coalesce(payload->>'station_code', '-'))
		FROM replication_log ORDER BY seq`)
	for i, e := range entries {
		gid, rest, _ := strings.Cut(e, " ")
		entries[i] = c.realGID(gid) + " " + rest
	}
	return entries
}

// logState returns gid's state in at's coordinator log, or "" if it has none.
func (c *cluster) logState(at config.NodeID, gid string) State {
	c.t.Helper()
	got := c.strings(at, `SELECT state FROM twopc_log WHERE gid = $1`, gid)
	if len(got) == 0 {
		return ""
	}
	return State(got[0])
}

// logEntries lists at's whole coordinator log as "gid state participants".
func (c *cluster) logEntries(at config.NodeID) []string {
	c.t.Helper()
	return c.strings(at, `
		SELECT concat_ws(' ', gid, state, array_to_string(participants, ','))
		FROM twopc_log ORDER BY gid`)
}

func eventually(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitResolved waits until none of the nodes holds a prepared transaction.
func (c *cluster) waitResolved(ids ...config.NodeID) {
	c.t.Helper()
	for _, id := range ids {
		if !eventually(c.t, waitTimeout, func() bool { return len(c.prepared(id)) == 0 }) {
			c.t.Fatalf("%s still has prepared transactions %v", id.Name(), c.prepared(id))
		}
	}
}

func decodeInto[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	return v
}

func row(id, rdt int64, station string) *ddbms.Row {
	return &ddbms.Row{StopID: id, RdtID: rdt, StationCode: station}
}

func insertOp(station string) fragmentation.Op {
	return fragmentation.Op{Kind: fragmentation.OpInsert, Row: row(0, 99, station)}
}

func updateOp(id int64, station string) fragmentation.Op {
	return fragmentation.Op{Kind: fragmentation.OpUpdate, StopID: id, Row: row(id, 99, station)}
}

func deleteOp(id int64) fragmentation.Op {
	return fragmentation.Op{Kind: fragmentation.OpDelete, StopID: id}
}
