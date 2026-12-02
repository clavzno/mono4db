package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/db"
	"transaction_management/internal/ddbms/fragmentation"
)

// testS0 and testIDBase are the metadata of the bootstrapped test databases.
const (
	testS0     = "M"
	testIDBase = int64(300)
)

// closedURL returns the base URL of a port on which nothing listens.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return "http://" + addr
}

// testConfig describes node self. Every node's URL is unreachable unless urls
// overrides it.
func testConfig(t *testing.T, self config.NodeID, urls map[config.NodeID]string) *config.Config {
	t.Helper()
	cfg := &config.Config{Self: self, URLs: map[config.NodeID]string{}}
	for _, id := range config.AllNodes {
		if u, ok := urls[id]; ok {
			cfg.URLs[id] = u
		} else {
			cfg.URLs[id] = closedURL(t)
		}
	}
	return cfg
}

// poolTo opens a pool to a database that is expected not to answer.
func poolTo(t *testing.T, addr string) *pgxpool.Pool {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split %q: %v", addr, err)
	}
	pool, err := db.Open(context.Background(), config.DBConfig{
		Host: host, Port: port, Name: "none", User: "none", Password: "none",
	})
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// downPool is a pool whose database refuses connections.
func downPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return poolTo(t, strings.TrimPrefix(closedURL(t), "http://"))
}

// bootstrap marks pool's node as bootstrapped.
func bootstrap(t *testing.T, pool *pgxpool.Pool, self config.NodeID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	meta := fragmentation.Metadata{S0: testS0, IDBase: testIDBase, IsBootstrapped: true}
	if err := fragmentation.ApplyMetadata(ctx, pool, self, meta); err != nil {
		t.Fatalf("apply metadata: %v", err)
	}
}

// serve sends one request to h, bounded by a timeout.
func serve(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, r).WithContext(ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestNew(t *testing.T) {
	cfg := testConfig(t, config.LeafA, nil)
	pool := downPool(t)
	s := New(cfg, pool)

	if s.node.Cfg != cfg || s.node.Pool != pool {
		t.Error("node does not use the given config and pool")
	}
	if s.node.Ready == nil || s.node.Ready.Load() {
		t.Fatal("a new node must have a ready flag that is false")
	}
	if s.participant.Self != cfg.Self || s.participant.Pool != pool {
		t.Error("participant is not built for this node")
	}
	if s.participant.Ready != s.node.Ready {
		t.Error("participant must share the node's ready flag")
	}
	if s.coordinator.Local != s.participant {
		t.Error("coordinator must use this node's participant")
	}
	if s.coordinator.Local.Ready != s.node.Ready {
		t.Error("coordinator must share the node's ready flag")
	}
	if s.coordinator.Cfg != cfg || s.coordinator.Pool != pool || s.coordinator.Read == nil {
		t.Error("coordinator is not fully wired")
	}

	other := New(cfg, pool)
	s.node.Ready.Store(true)
	if other.node.Ready.Load() {
		t.Error("two servers must not share a ready flag")
	}
}

// endpoints lists every route with a concrete path that matches it.
var endpoints = []struct{ method, path, pattern string }{
	// for RouteInfo page
	// for EditRouteTime page
	{"GET", "/api/routes", "GET /api/routes"},
	// for MakeRoute page
	{"POST", "/api/routes", "POST /api/routes"},
	// for RouteInfo page
	// for EditRouteTime page
	{"GET", "/internal/routes", "GET /internal/routes"},
	{"GET", "/api/stops/1", "GET /api/stops/{stop_id}"},
	{"GET", "/api/stops", "GET /api/stops"},
	{"POST", "/api/stops", "POST /api/stops"},
	{"PUT", "/api/stops/1", "PUT /api/stops/{stop_id}"},
	{"DELETE", "/api/stops/1", "DELETE /api/stops/{stop_id}"},
	{"GET", "/internal/health", "GET /internal/health"},
	{"GET", "/internal/stops/1", "GET /internal/stops/{stop_id}"},
	{"GET", "/internal/stops", "GET /internal/stops"},
	{"POST", "/internal/2pc/prepare", "POST /internal/2pc/prepare"},
	{"POST", "/internal/2pc/commit", "POST /internal/2pc/commit"},
	{"POST", "/internal/2pc/abort", "POST /internal/2pc/abort"},
	{"GET", "/internal/2pc/status/site1-1", "GET /internal/2pc/status/{gid}"},
	{"GET", "/internal/log", "GET /internal/log"},
	{"POST", "/admin/bootstrap", "POST /admin/bootstrap"},
	{"POST", "/internal/bootstrap/meta", "POST /internal/bootstrap/meta"},
	{"POST", "/internal/bootstrap/rows", "POST /internal/bootstrap/rows"},
}

func TestRoutesRegistered(t *testing.T) {
	h := New(testConfig(t, config.Central, nil), downPool(t)).Routes()
	mux, ok := h.(*http.ServeMux)
	if !ok {
		t.Fatalf("Routes() is a %T, want *http.ServeMux", h)
	}
	for _, e := range endpoints {
		t.Run(e.method+" "+e.path, func(t *testing.T) {
			_, got := mux.Handler(httptest.NewRequest(e.method, e.path, nil))
			if got != e.pattern {
				t.Errorf("matched pattern %q, want %q", got, e.pattern)
			}
		})
	}
}

func TestRoutesWrongMethod(t *testing.T) {
	h := New(testConfig(t, config.Central, nil), downPool(t)).Routes()

	allowed := map[string][]string{}
	for _, e := range endpoints {
		allowed[e.path] = append(allowed[e.path], e.method)
	}
	for path, methods := range allowed {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH"} {
			if slices.Contains(methods, method) {
				continue
			}
			t.Run(method+" "+path, func(t *testing.T) {
				w := serve(t, h, method, path, "")
				if w.Code != http.StatusMethodNotAllowed {
					t.Errorf("status %d, want 405 (allowed: %v)", w.Code, methods)
				}
			})
		}
	}
}

func TestRoutesFrontend(t *testing.T) {
	h := New(testConfig(t, config.Central, nil), downPool(t)).Routes()
	index, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("read embedded index.html: %v", err)
	}

	w := serve(t, h, "GET", "/", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200", w.Code)
	}
	if w.Body.String() != string(index) {
		t.Error("GET / did not return the embedded index.html")
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type %q, want text/html", ct)
	}

	if w := serve(t, h, "GET", "/no-such-file", ""); w.Code != http.StatusNotFound {
		t.Errorf("GET /no-such-file: status %d, want 404", w.Code)
	}
}
