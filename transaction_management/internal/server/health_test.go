package server

import (
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/testutil"
)

// checkHealth calls GET /internal/health and compares the status and the whole
// JSON body.
func checkHealth(t *testing.T, s *Server, status int, db string, bootstrapped, caughtUp bool) {
	t.Helper()
	w := serve(t, s.Routes(), "GET", "/internal/health", "")
	if w.Code != status {
		t.Errorf("status %d, want %d", w.Code, status)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", w.Body, err)
	}
	want := map[string]any{
		"node":         string(s.node.Cfg.Self),
		"name":         s.node.Cfg.Self.Name(),
		"db":           db,
		"bootstrapped": bootstrapped,
		"caught_up":    caughtUp,
	}
	if !maps.Equal(got, want) {
		t.Errorf("body %v, want %v", got, want)
	}
}

func TestHealthDBDown(t *testing.T) {
	for _, self := range config.AllNodes {
		t.Run(self.Name(), func(t *testing.T) {
			s := New(testConfig(t, self, nil), downPool(t))
			checkHealth(t, s, http.StatusServiceUnavailable, "down", false, false)

			// A ready flag left over from before the outage changes nothing.
			s.node.Ready.Store(true)
			checkHealth(t, s, http.StatusServiceUnavailable, "down", false, false)
		})
	}
}

// A database that accepts connections but never answers must not hang the
// health check beyond pingTimeout.
func TestHealthDBHangs(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	s := New(testConfig(t, config.Central, nil), poolTo(t, l.Addr().String()))
	// Runs before the pool is closed, so that pending connects fail.
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})

	start := time.Now()
	checkHealth(t, s, http.StatusServiceUnavailable, "down", false, false)
	if d := time.Since(start); d > pingTimeout+time.Second {
		t.Errorf("health took %v, want about %v", d, pingTimeout)
	}
}

func TestHealthLifecycle(t *testing.T) {
	for _, self := range config.AllNodes {
		t.Run(self.Name(), func(t *testing.T) {
			pool := testutil.NewDB(t)
			s := New(testConfig(t, self, nil), pool)

			t.Run("not bootstrapped", func(t *testing.T) {
				checkHealth(t, s, http.StatusServiceUnavailable, "up", false, false)
			})
			t.Run("ready but not bootstrapped", func(t *testing.T) {
				s.node.Ready.Store(true)
				defer s.node.Ready.Store(false)
				checkHealth(t, s, http.StatusServiceUnavailable, "up", false, false)
			})
			bootstrap(t, pool, self)
			t.Run("bootstrapped, not caught up", func(t *testing.T) {
				checkHealth(t, s, http.StatusServiceUnavailable, "up", true, false)
			})
			t.Run("ready", func(t *testing.T) {
				s.node.Ready.Store(true)
				checkHealth(t, s, http.StatusOK, "up", true, true)
			})
			t.Run("not ready again", func(t *testing.T) {
				s.node.Ready.Store(false)
				checkHealth(t, s, http.StatusServiceUnavailable, "up", true, false)
			})
		})
	}
}
