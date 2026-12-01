package server

import (
	"context"
	"net/http"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/httpx"
)

// pingTimeout bounds how long GET /internal/health waits for the local
// database ping and metadata lookup.
const pingTimeout = 2 * time.Second

// healthResponse is the body of GET /internal/health.
// The field Name is always one of "C", "A" or "B".
// The field DB is either "up" or "down".
// The field Bootstrapped is true once initial fragmentation has completed.
// The field CaughtUp is true once startup recovery and catch-up have finished.
type healthResponse struct {
	Node         config.NodeID `json:"node"`
	Name         string        `json:"name"`
	DB           string        `json:"db"`
	Bootstrapped bool          `json:"bootstrapped"`
	CaughtUp     bool          `json:"caught_up"`
}

// health serves GET /internal/health. It responds 200 only if the node's
// database answers a ping within pingTimeout, the node is bootstrapped and it
// is caught up; otherwise 503.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	cfg, pool := s.node.Cfg, s.node.Pool
	resp := healthResponse{Node: cfg.Self, Name: cfg.Self.Name(), DB: "up"}

	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if err := pool.Ping(ctx); err != nil {
		resp.DB = "down"
	} else if _, err := fragmentation.RequireBootstrapped(ctx, pool); err == nil {
		resp.Bootstrapped = true
		resp.CaughtUp = s.node.Ready.Load()
	}

	status := http.StatusOK
	if !resp.CaughtUp {
		status = http.StatusServiceUnavailable
	}
	httpx.WriteJSON(w, status, resp)
}
