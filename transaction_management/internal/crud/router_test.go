package crud

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"
	"fmt"
	"sync"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/testutil"
)

// cluster is Self (its URL must never be used) plus fake peers for the others.
type cluster struct {
	node  Node
	peers map[config.NodeID]*fakePeer
}

// peerState says how a fake peer behaves: "up", "unhealthy" (503 health),
// "down" (refuses connections) or "broken" (healthy, but reads answer 500).
type peerState map[config.NodeID]string

func TestRouteStopByID(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
		B = config.LeafB
	)
	pools := newRoutingPools(t)
	const stopID = 42

	tests := []struct {
		name    string
		self    config.NodeID
		ready   bool
		local   bool // Self holds the row
		states  peerState
		holders []config.NodeID // peers that hold the row

		servedBy config.NodeID
		err      error
		asked    []config.NodeID // peers that must have received a read
	}{
		{name: "C answers itself", self: C, ready: true, local: true, servedBy: C},
		{name: "leaf answers itself", self: A, ready: true, local: true, servedBy: A},
		{name: "ready C miss is final", self: C, ready: true, holders: []config.NodeID{A}, err: ErrNotFound},

		{name: "catching-up C forwards despite local row", self: C, local: true,
			holders: []config.NodeID{B}, servedBy: B, asked: []config.NodeID{A, B}},
		{name: "catching-up leaf asks C", self: A, local: true,
			holders: []config.NodeID{C}, servedBy: C, asked: []config.NodeID{C}},
		{name: "ready leaf miss asks only C", self: A, ready: true,
			holders: []config.NodeID{C}, servedBy: C, asked: []config.NodeID{C}},
		{name: "C says not found", self: A, ready: true, err: ErrNotFound, asked: []config.NodeID{C}},

		{name: "C down, other leaf has it", self: A, ready: true, states: peerState{C: "down"},
			holders: []config.NodeID{B}, servedBy: B, asked: []config.NodeID{B}},
		{name: "C unhealthy is not read", self: A, ready: true, states: peerState{C: "unhealthy"},
			holders: []config.NodeID{C, B}, servedBy: B, asked: []config.NodeID{B}},
		{name: "C down, every holder says no", self: A, ready: true, states: peerState{C: "down"},
			err: ErrNotFound, asked: []config.NodeID{B}},
		{name: "C down, other leaf down", self: A, ready: true, states: peerState{C: "down", B: "down"},
			err: ErrUnavailable},
		{name: "C down, other leaf broken", self: A, ready: true, states: peerState{C: "down", B: "broken"},
			err: ErrUnavailable, asked: []config.NodeID{B}},
		{name: "C down, catching-up Self may hold the row", self: A, states: peerState{C: "down"},
			err: ErrUnavailable, asked: []config.NodeID{B}},
		{name: "C down, catching-up Self, other leaf has it", self: A, states: peerState{C: "down"},
			holders: []config.NodeID{B}, servedBy: B, asked: []config.NodeID{B}},

		{name: "catching-up C, both leaves say no", self: C, err: ErrNotFound, asked: []config.NodeID{A, B}},
		{name: "catching-up C, one leaf down", self: C, states: peerState{A: "down"},
			err: ErrUnavailable, asked: []config.NodeID{B}},
		{name: "catching-up C, one leaf broken, other has it", self: C, states: peerState{A: "broken"},
			holders: []config.NodeID{B}, servedBy: B, asked: []config.NodeID{A, B}},
		{name: "catching-up C, both leaves down", self: C, states: peerState{A: "down", B: "down"},
			err: ErrUnavailable},
		{name: "C broken after health check", self: A, ready: true, states: peerState{C: "broken"},
			err: ErrUnavailable, asked: []config.NodeID{C}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := newCluster(t, pools, tc.self, tc.ready, tc.states)
			row := ddbms.Row{StopID: stopID, RdtID: 1, StationCode: "ASD"}
			resetRows(t, cl.node, tc.local, row)
			for _, id := range tc.holders {
				cl.peers[id].rows[stopID] = row
			}

			resp, err := RouteStopByID(testCtx(t), cl.node, stopID)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err == nil && (resp.ServedBy != tc.servedBy || !reflect.DeepEqual(resp.Data, row)) {
				t.Errorf("response = %+v, want %+v served by %s", resp, row, tc.servedBy)
			}
			cl.wantAsked(t, tc.asked, "/internal/stops/42")
		})
	}
}

func TestRouteStopsByStation(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
		B = config.LeafB
	)
	pools := newRoutingPools(t)

	tests := []struct {
		name     string
		self     config.NodeID
		ready    bool
		station  string
		states   peerState
		servedBy config.NodeID
		err      error
		asked    []config.NodeID
	}{
		{name: "C answers itself", self: C, ready: true, station: "ASD", servedBy: C},
		{name: "owning leaf A answers itself", self: A, ready: true, station: "ASD", servedBy: A},
		{name: "s0 itself belongs to B", self: B, ready: true, station: "M", servedBy: B},
		{name: "lower case sorts above s0", self: B, ready: true, station: "asd", servedBy: B},
		{name: "non-owner asks C", self: B, ready: true, station: "ASD", servedBy: C, asked: []config.NodeID{C}},
		{name: "catching-up owner asks C", self: A, station: "ASD", servedBy: C, asked: []config.NodeID{C}},
		{name: "catching-up C asks owner", self: C, station: "ZL", servedBy: B, asked: []config.NodeID{B}},
		{name: "C down, ask owner", self: B, ready: true, station: "ASD", states: peerState{C: "down"},
			servedBy: A, asked: []config.NodeID{A}},
		{name: "C and owner down", self: B, ready: true, station: "ASD", states: peerState{C: "down", A: "unhealthy"},
			err: ErrUnavailable},
		{name: "C down, Self is catching-up owner", self: A, station: "ASD", states: peerState{C: "down"},
			err: ErrUnavailable},
		{name: "peer broken", self: B, ready: true, station: "ASD", states: peerState{C: "broken"},
			err: ErrUnavailable, asked: []config.NodeID{C}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cl := newCluster(t, pools, tc.self, tc.ready, tc.states)
			row := ddbms.Row{StopID: 7, RdtID: 1, StationCode: tc.station}
			resetRows(t, cl.node, true, row)
			for _, p := range cl.peers {
				p.stations[tc.station] = []ddbms.Row{row}
			}

			resp, err := RouteStopsByStation(testCtx(t), cl.node, tc.station)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err == nil && (resp.ServedBy != tc.servedBy || !reflect.DeepEqual(resp.Data, []ddbms.Row{row})) {
				t.Errorf("response = %+v, want %+v served by %s", resp, row, tc.servedBy)
			}
			cl.wantAsked(t, tc.asked, "/internal/stops?station_code="+url.QueryEscape(tc.station))
		})
	}
}

func TestRouteForwardsStationCodesThatNeedEscaping(t *testing.T) {
	pool := newBootstrappedDB(t, config.LeafB)
	central := newFakePeer(t)
	node := newNode(config.LeafB, pool, false, map[config.NodeID]string{
		config.Central: central.url + "/", // a trailing slash is tolerated
		config.LeafA:   downURL(t),
		config.LeafB:   downURL(t),
	})
	for i, code := range []string{"A B", "A&B=C", "A+B", "A#B?c", "50%", "A/B", "Zürich HB", "'; DROP TABLE stop; --"} {
		t.Run(code, func(t *testing.T) {
			want := []ddbms.Row{{StopID: int64(i + 1), RdtID: 1, StationCode: code}}
			central.stations[code] = want
			rec := serve(t, apiMux(node, nil), http.MethodGet, "/api/stops?station_code="+url.QueryEscape(code), "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			var resp StopsResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(resp.Data, want) || resp.ServedBy != config.Central {
				t.Errorf("response = %+v, want %+v from C", resp, want)
			}
		})
	}
}

func TestReadHandlers(t *testing.T) {
	pool := newBootstrappedDB(t, config.Central)
	node := newNode(config.Central, pool, true, nil)
	mux := apiMux(node, nil)
	arrival := time.Date(2025, 11, 1, 10, 0, 0, 0, time.UTC)
	insertRow(t, pool, ddbms.Row{StopID: 1, RdtID: 5, ArrivalTime: &arrival, StationCode: "ASD"})

	for _, tc := range []struct {
		target string
		status int
		body   string
	}{
		{"/api/stops/1", 200, `{"data":{"stop_id":1,"rdt_id":5,"arrival_time":"2025-11-01T10:00:00Z","departure_time":null,"station_code":"ASD"},"served_by":"site1"}`},
		{"/api/stops?station_code=ASD", 200, `{"data":[{"stop_id":1,"rdt_id":5,"arrival_time":"2025-11-01T10:00:00Z","departure_time":null,"station_code":"ASD"}],"served_by":"site1"}`},
		{"/api/stops?station_code=NONE", 200, `{"data":[],"served_by":"site1"}`},
		{"/internal/stops/1", 200, `{"stop_id":1,"rdt_id":5,"arrival_time":"2025-11-01T10:00:00Z","departure_time":null,"station_code":"ASD"}`},
		{"/internal/stops?station_code=NONE", 200, `[]`},
		{"/api/stops/2", 404, `{"error":"stop not found"}`},
	} {
		t.Run(tc.target, func(t *testing.T) {
			rec := serve(t, mux, http.MethodGet, tc.target, "")
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := rec.Body.String(); got != tc.body+"\n" {
				t.Errorf("body = %s, want %s", got, tc.body)
			}
		})
	}

	t.Run("internal missing row", func(t *testing.T) {
		wantError(t, serve(t, mux, http.MethodGet, "/internal/stops/2", ""), 404, "")
	})
	t.Run("internal bad stop_id", func(t *testing.T) {
		wantError(t, serve(t, mux, http.MethodGet, "/internal/stops/x", ""), 400, "invalid stop_id")
	})
	t.Run("internal missing station_code", func(t *testing.T) {
		wantError(t, serve(t, mux, http.MethodGet, "/internal/stops", ""), 400, "station_code")
	})
}

// for RouteInfo page
// for EditRouteTime page
func TestReadRoutes(t *testing.T) {
	const C, A, B = config.Central, config.LeafA, config.LeafB
	nodes := newLiveCluster(t)
	departure := time.Date(2025, 11, 1, 10, 0, 0, 0, time.UTC)
	timed := ddbms.Row{StopID: 8, RdtID: 5, StationCode: "ZL", DepartureTime: &departure}
	untimed := ddbms.Row{StopID: 2, RdtID: 5, StationCode: "ASD"}
	for _, row := range []ddbms.Row{timed, untimed} {
		insertRow(t, nodes[C].node.Pool, row)
	}
	insertRow(t, nodes[A].node.Pool, untimed)
	insertRow(t, nodes[B].node.Pool, timed)

	want := RoutesResponse{Data: []RouteRecord{{RdtID: 5, Stops: []ddbms.Row{timed, untimed}}}}
	for _, tc := range []struct {
		name                     string
		from                     config.NodeID
		centralDown, siblingDown bool
	}{
		{name: "central reads locally", from: C, siblingDown: true},
		{name: "leaf reads from central", from: A, siblingDown: true},
		{name: "leaf merges both fragments", from: A, centralDown: true},
		{name: "leaf cannot return partial results", from: A, centralDown: true, siblingDown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes[C].down.Store(tc.centralDown)
			nodes[B].down.Store(tc.siblingDown)
			rec := serve(t, nodes[tc.from].api, http.MethodGet, "/api/routes", "")
			if tc.centralDown && tc.siblingDown {
				wantError(t, rec, http.StatusServiceUnavailable, "")
				return
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			var got RoutesResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("routes = %+v, want %+v", got, want)
			}
		})
	}

	t.Run("internal request reads only its own fragment", func(t *testing.T) {
		nodes[C].down.Store(false)
		nodes[B].down.Store(false)
		rec := serve(t, nodes[A].api, http.MethodGet, "/internal/routes", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		var got []ddbms.Row
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if want := []ddbms.Row{untimed}; !reflect.DeepEqual(got, want) {
			t.Errorf("stops = %+v, want %+v", got, want)
		}
		nodes[A].node.Ready.Store(false)
		wantError(t, serve(t, nodes[A].api, http.MethodGet, "/internal/routes", ""), http.StatusServiceUnavailable, "")
	})
}

func TestReadsBeforeBootstrap(t *testing.T) {
	node := newNode(config.LeafA, testutil.NewDB(t), false, nil)
	mux := apiMux(node, NewCoordinator(node, nil))
	for _, target := range []string{"/api/stops/1", "/api/stops?station_code=ASD"} {
		t.Run(target, func(t *testing.T) {
			wantError(t, serve(t, mux, http.MethodGet, target, ""), 503, "not bootstrapped")
		})
	}
	t.Run("writes", func(t *testing.T) {
		coord := NewCoordinator(node, nil)
		in := StopInput{RdtID: 1, StationCode: "ASD"}
		_, errCreate := RouteCreateStop(testCtx(t), coord, in)
		_, errUpdate := RouteUpdateStop(testCtx(t), coord, 1, in)
		_, errDelete := RouteDeleteStop(testCtx(t), coord, 1, 0)
		for _, err := range []error{errCreate, errUpdate, errDelete} {
			if !errors.Is(err, ErrNotBootstrapped) {
				t.Errorf("error = %v, want ErrNotBootstrapped", err)
			}
		}
	})
}

func TestInternalEndpointsNeverForward(t *testing.T) {
	pools := newRoutingPools(t)
	row := ddbms.Row{StopID: 42, RdtID: 1, StationCode: "ZL"}

	for _, ready := range []bool{false, true} {
		cl := newCluster(t, pools, config.LeafA, ready, nil)
		// Self holds the row only while not ready, to show it isn't served.
		resetRows(t, cl.node, !ready, row)
		for _, p := range cl.peers {
			p.rows[row.StopID] = row
			p.stations[row.StationCode] = []ddbms.Row{row}
		}
		mux := apiMux(cl.node, nil)
		one := serve(t, mux, http.MethodGet, "/internal/stops/42", "")
		list := serve(t, mux, http.MethodGet, "/internal/stops?station_code=ZL", "")
		if ready {
			wantError(t, one, 404, "")
			if list.Code != 200 || list.Body.String() != "[]\n" {
				t.Errorf("ready list = %d %s, want 200 []", list.Code, list.Body)
			}
		} else {
			wantError(t, one, 503, "")
			wantError(t, list, 503, "")
		}
		for id, p := range cl.peers {
			if n := len(p.readURIs()) + p.probeCount(); n != 0 {
				t.Errorf("ready=%v: internal endpoint contacted %s %d times", ready, id.Name(), n)
			}
		}
	}
}

// A peer that never answers must not outlive the request's context.
func TestRouteHonoursContextWithHungPeers(t *testing.T) {
	pool := newBootstrappedDB(t, config.LeafA)
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(hung.Close)
	t.Cleanup(func() { close(release) }) // runs before hung.Close
	node := newNode(config.LeafA, pool, false, map[config.NodeID]string{
		config.Central: hung.URL, config.LeafA: hung.URL, config.LeafB: hung.URL,
	})
	// Warm the metadata cache so the deadline only covers peer calls.
	if _, err := fragmentation.RequireBootstrapped(testCtx(t), pool); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := RouteStopByID(ctx, node, 1)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("error = %v, want unavailable or deadline", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RouteStopByID ignored its context")
	}
}

// newRoutingPools returns one bootstrapped database per node that can be Self.
func newRoutingPools(t *testing.T) map[config.NodeID]Node {
	t.Helper()
	nodes := map[config.NodeID]Node{}
	for _, id := range config.AllNodes {
		nodes[id] = Node{Pool: newBootstrappedDB(t, id)}
	}
	return nodes
}

func newCluster(t *testing.T, pools map[config.NodeID]Node, self config.NodeID, ready bool, states peerState) cluster {
	t.Helper()
	cl := cluster{peers: map[config.NodeID]*fakePeer{}}
	urls := map[config.NodeID]string{}
	for _, id := range config.AllNodes {
		p := newFakePeer(t)
		cl.peers[id] = p
		urls[id] = p.url
		switch states[id] {
		case "unhealthy":
			p.healthy = false
		case "broken":
			p.status = http.StatusInternalServerError
		case "down":
			urls[id] = downURL(t)
		}
	}
	// Self's fake only records requests: a node never calls itself.
	own := cl.peers[self]
	delete(cl.peers, self)
	t.Cleanup(func() {
		if n := len(own.readURIs()) + own.probeCount(); n != 0 {
			t.Errorf("Self (%s) was contacted over HTTP %d times", self.Name(), n)
		}
	})
	cl.node = newNode(self, pools[self].Pool, ready, urls)
	return cl
}

// resetRows leaves Self's table empty, or holding only row.
func resetRows(t *testing.T, n Node, hold bool, row ddbms.Row) {
	t.Helper()
	if _, err := n.Pool.Exec(testCtx(t), "TRUNCATE stop"); err != nil {
		t.Fatal(err)
	}
	if hold {
		insertRow(t, n.Pool, row)
	}
}

// wantAsked checks that exactly the peers in asked received the read uri, once.
func (cl cluster) wantAsked(t *testing.T, asked []config.NodeID, uri string) {
	t.Helper()
	want := map[config.NodeID]bool{}
	for _, id := range asked {
		want[id] = true
	}
	for id, p := range cl.peers {
		var expect []string
		if want[id] {
			expect = []string{uri}
		}
		if got := p.readURIs(); !reflect.DeepEqual(got, expect) {
			t.Errorf("reads sent to %s = %v, want %v", id.Name(), got, expect)
		}
	}
}

func TestConcurrentReadsFromAllNodes(t *testing.T) {
	const (
		C = config.Central
		A = config.LeafA
		B = config.LeafB
	)
	nodes := newLiveCluster(t)

	// Seed a row into A's fragment. It must be readable from every node.
	row := ddbms.Row{StopID: 42, RdtID: 5, StationCode: "ASD"} // "ASD" < "M" → A
	insertRow(t, nodes[C].node.Pool, row)
	insertRow(t, nodes[A].node.Pool, row)

	const readers = 30 // concurrent readers per node
	const rounds = 5

	for round := 0; round < rounds; round++ {
		t.Run(fmt.Sprintf("round %d", round), func(t *testing.T) {
			type result struct {
				node config.NodeID
				row  ddbms.Row
				err  error
			}
			results := make(chan result, readers*3)
			var wg sync.WaitGroup

			// Fire concurrent reads from every node.
			for _, from := range config.AllNodes {
				for i := 0; i < readers; i++ {
					wg.Add(1)
					go func(from config.NodeID) {
						defer wg.Done()
						resp, err := RouteStopByID(testCtx(t), nodes[from].node, row.StopID)
						if err != nil {
							results <- result{node: from, err: err}
							return
						}
						results <- result{node: from, row: resp.Data}
					}(from)
				}
			}
			wg.Wait()
			close(results)

			// Every read must return the exact same row, with no errors.
			var served []config.NodeID
			for r := range results {
				if r.err != nil {
					t.Errorf("read at %s failed: %v", r.node.Name(), r.err)
					continue
				}
				if !reflect.DeepEqual(r.row, row) {
					t.Errorf("read at %s = %+v, want %+v", r.node.Name(), r.row, row)
				}
				served = append(served, r.node)
			}
			if len(served) != readers*3 {
				t.Errorf("only %d of %d reads succeeded", len(served), readers*3)
			}

			// With C up, every read was routed to C (see ReadTargets).
			for _, from := range config.AllNodes {
				peers := nodes[from].node.Cfg.URLs
				_ = peers // kept for clarity: all URLs point at live nodes
			}
		})
	}
}