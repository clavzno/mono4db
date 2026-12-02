package twopc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
)

// Short names for the nodes.
const (
	nC = config.Central
	nA = config.LeafA
	nB = config.LeafB
)

func TestCheckAvailable(t *testing.T) {
	type nodes = []config.NodeID
	// Every subset of P(q) as D, with whether the write must be refused.
	pair := func(leaf config.NodeID) []struct {
		down    nodes
		refused bool
	} {
		return []struct {
			down    nodes
			refused bool
		}{
			{nodes{}, false},
			{nodes{nC}, false},
			{nodes{leaf}, false},
			{nodes{nC, leaf}, true},
		}
	}
	move := []struct {
		down    nodes
		refused bool
	}{
		{nodes{}, false},
		{nodes{nC}, true}, // no move between leaves while C is down
		{nodes{nA}, false},
		{nodes{nB}, false},
		{nodes{nC, nA}, true},
		{nodes{nC, nB}, true},
		{nodes{nA, nB}, false},
		{nodes{nC, nA, nB}, true},
	}

	shapes := []struct {
		name  string
		kind  fragmentation.OpKind
		parts nodes
		cases []struct {
			down    nodes
			refused bool
		}
	}{
		{"insert A", fragmentation.OpInsert, nodes{nC, nA}, pair(nA)},
		{"insert B", fragmentation.OpInsert, nodes{nC, nB}, pair(nB)},
		{"update within A", fragmentation.OpUpdate, nodes{nC, nA}, pair(nA)},
		{"update within B", fragmentation.OpUpdate, nodes{nC, nB}, pair(nB)},
		{"delete A", fragmentation.OpDelete, nodes{nC, nA}, pair(nA)},
		{"delete B", fragmentation.OpDelete, nodes{nC, nB}, pair(nB)},
		{"move", fragmentation.OpUpdate, nodes{nC, nA, nB}, move},
	}

	for _, s := range shapes {
		for _, tc := range s.cases {
			name := s.name + "/down"
			for _, id := range tc.down {
				name += " " + id.Name()
			}
			t.Run(name, func(t *testing.T) {
				op := fragmentation.Op{Kind: s.kind, StopID: 1}
				parts := map[config.NodeID]fragmentation.Op{}
				for _, id := range s.parts {
					parts[id] = op
				}
				down := map[config.NodeID]fragmentation.Op{}
				for _, id := range tc.down {
					down[id] = op
				}
				err := checkAvailable(op, parts, down)
				if tc.refused && !errors.Is(err, ErrUnavailable) {
					t.Errorf("err = %v, want ErrUnavailable", err)
				}
				if !tc.refused && err != nil {
					t.Errorf("err = %v, want nil", err)
				}
			})
		}
	}
}

func TestSplit(t *testing.T) {
	var mu sync.Mutex
	probed := map[config.NodeID]int{}
	var unhealthy [3]atomic.Bool
	urls := map[config.NodeID]string{}
	for i, id := range config.AllNodes {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/internal/health" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			mu.Lock()
			probed[id]++
			mu.Unlock()
			if unhealthy[i].Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}))
		t.Cleanup(srv.Close)
		urls[id] = srv.URL + "/" // a trailing slash must not matter
	}

	all := []config.NodeID{nC, nA, nB}
	tests := []struct {
		name       string
		self       config.NodeID
		parts      []config.NodeID
		unhealthy  []config.NodeID
		wantActive []config.NodeID
		wantDown   []config.NodeID
	}{
		{"all up, order C A B", nC, all, nil, all, nil},
		{"self B keeps order", nB, all, nil, all, nil},
		{"C down", nA, all, []config.NodeID{nC}, []config.NodeID{nA, nB}, []config.NodeID{nC}},
		{"leaves down", nC, all, []config.NodeID{nA, nB}, []config.NodeID{nC}, []config.NodeID{nA, nB}},
		{"self is never probed or down", nA, all, all, []config.NodeID{nA}, []config.NodeID{nC, nB}},
		{"coordinator outside P(q)", nB, []config.NodeID{nC, nA}, nil, []config.NodeID{nC, nA}, nil},
		{"every participant down", nB, []config.NodeID{nC, nA}, all, nil, []config.NodeID{nC, nA}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			clear(probed)
			mu.Unlock()
			for i, id := range config.AllNodes {
				unhealthy[i].Store(slices.Contains(tc.unhealthy, id))
			}
			parts := map[config.NodeID]fragmentation.Op{}
			for i, id := range tc.parts {
				parts[id] = fragmentation.Op{Kind: fragmentation.OpDelete, StopID: int64(i + 1)}
			}
			co := &Coordinator{Cfg: &config.Config{Self: tc.self, URLs: urls}}

			active, down := co.split(testCtx(t), parts)

			if !slices.Equal(active, tc.wantActive) {
				t.Errorf("active = %v, want %v", active, tc.wantActive)
			}
			if len(down) != len(tc.wantDown) {
				t.Errorf("down = %v, want %v", down, tc.wantDown)
			}
			for _, id := range tc.wantDown {
				if !reflect.DeepEqual(down[id], parts[id]) {
					t.Errorf("down[%s] = %+v, want %+v", id, down[id], parts[id])
				}
			}
			mu.Lock()
			defer mu.Unlock()
			for _, id := range config.AllNodes {
				want := 0
				if id != tc.self && slices.Contains(tc.parts, id) {
					want = 1
				}
				if probed[id] != want {
					t.Errorf("health checks of %s = %d, want %d", id, probed[id], want)
				}
			}
		})
	}

	t.Run("unreachable peer is down", func(t *testing.T) {
		dead := httptest.NewServer(http.NotFoundHandler())
		dead.Close()
		co := &Coordinator{Cfg: &config.Config{Self: nC, URLs: map[config.NodeID]string{nA: dead.URL}}}
		active, down := co.split(testCtx(t), map[config.NodeID]fragmentation.Op{nC: {}, nA: {}})
		if _, ok := down[nA]; !ok || !slices.Equal(active, []config.NodeID{nC}) {
			t.Errorf("active = %v, down = %v", active, down)
		}
	})
}

func TestHandlersRejectBadJSON(t *testing.T) {
	// No pool: a request that doesn't decode must never reach the database.
	mux := http.NewServeMux()
	(&Participant{Self: nC, Ready: new(atomic.Bool)}).Register(mux)

	for _, action := range []string{"prepare", "commit", "abort"} {
		for name, body := range map[string]string{
			"empty":      "",
			"truncated":  `{"gid":"site1-1"`,
			"not json":   "commit please",
			"wrong type": `{"gid":5}`,
		} {
			t.Run(action+"/"+name, func(t *testing.T) {
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/internal/2pc/"+action, strings.NewReader(body))
				mux.ServeHTTP(w, req.WithContext(testCtx(t)))
				if w.Code != http.StatusBadRequest {
					t.Errorf("status = %d, want 400", w.Code)
				}
			})
		}
	}
}

func TestCoordinateNotReady(t *testing.T) {
	// Neither a pool nor peers: a node that isn't ready must refuse first.
	co := &Coordinator{Cfg: &config.Config{Self: nC}, Local: &Participant{Self: nC, Ready: new(atomic.Bool)}}
	_, err := co.Coordinate(context.Background(), insertOp("AAA"), 0)
	if !errors.Is(err, ErrNotReady) {
		t.Errorf("err = %v, want ErrNotReady", err)
	}
}
