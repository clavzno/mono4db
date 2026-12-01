package crud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/httpx"
	"transaction_management/internal/testutil"
)

// testS0 splits the test data: station codes below "M" belong to A.
const (
	testS0     = "M"
	testIDBase = 300
)

func testCtx(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// newBootstrappedDB returns a fresh database set up as node id.
func newBootstrappedDB(t *testing.T, id config.NodeID) *pgxpool.Pool {
	t.Helper()
	pool := testutil.NewDB(t)
	meta := fragmentation.Metadata{S0: testS0, IDBase: testIDBase, IsBootstrapped: true}
	if err := fragmentation.ApplyMetadata(testCtx(t), pool, id, meta); err != nil {
		t.Fatalf("apply metadata: %v", err)
	}
	return pool
}

func newNode(self config.NodeID, pool *pgxpool.Pool, ready bool, urls map[config.NodeID]string) Node {
	flag := new(atomic.Bool)
	flag.Store(ready)
	return Node{Cfg: &config.Config{Self: self, URLs: urls}, Pool: pool, Ready: flag}
}

func insertRow(t *testing.T, pool *pgxpool.Pool, row ddbms.Row) {
	t.Helper()
	if err := fragmentation.InsertRowsToSelf(testCtx(t), pool, []ddbms.Row{row}); err != nil {
		t.Fatalf("insert row %d: %v", row.StopID, err)
	}
}

// fakePeer is a stand-in for another node's web app.
type fakePeer struct {
	url string

	mu       sync.Mutex
	healthy  bool
	status   int // if non-zero, every read answers with it
	rows     map[int64]ddbms.Row
	stations map[string][]ddbms.Row
	reads    []string // request URIs of reads
	probes   int      // health checks
}

func newFakePeer(t *testing.T) *fakePeer {
	t.Helper()
	p := &fakePeer{healthy: true, rows: map[int64]ddbms.Row{}, stations: map[string][]ddbms.Row{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/health", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.probes++
		status := http.StatusOK
		if !p.healthy {
			status = http.StatusServiceUnavailable
		}
		w.WriteHeader(status)
	})
	read := func(w http.ResponseWriter, r *http.Request, answer func() (int, any)) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.reads = append(p.reads, r.URL.RequestURI())
		if p.status != 0 {
			httpx.WriteJSON(w, p.status, map[string]string{"error": "forced"})
			return
		}
		status, body := answer()
		httpx.WriteJSON(w, status, body)
	}
	mux.HandleFunc("GET /internal/stops/{stop_id}", func(w http.ResponseWriter, r *http.Request) {
		read(w, r, func() (int, any) {
			for id, row := range p.rows {
				if r.URL.Path == stopPath("/internal", id) {
					return http.StatusOK, row
				}
			}
			return http.StatusNotFound, map[string]string{"error": "stop not found"}
		})
	})
	mux.HandleFunc("GET /internal/stops", func(w http.ResponseWriter, r *http.Request) {
		read(w, r, func() (int, any) {
			rows := p.stations[r.URL.Query().Get("station_code")]
			if rows == nil {
				rows = []ddbms.Row{}
			}
			return http.StatusOK, rows
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p.url = srv.URL
	return p
}

func (p *fakePeer) readURIs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.reads...)
}

func (p *fakePeer) probeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.probes
}

// downURL returns the base URL of a server that refuses connections.
func downURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return srv.URL
}
