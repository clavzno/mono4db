package server

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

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
type healthResponse struct {
	Node         config.NodeID `json:"node"`
	Name         string        `json:"name"`
	DB           string        `json:"db"`
	Bootstrapped bool          `json:"bootstrapped"`
}

// health serves GET /internal/health. It responds 200 if the node's database
// answers a ping within pingTimeout and the node is bootstrapped, and 503
// otherwise.
func health(cfg *config.Config, pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp := healthResponse{Node: cfg.Self, Name: cfg.Self.Name(), DB: "up"}
		status := http.StatusOK

		ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			resp.DB = "down"
			status = http.StatusServiceUnavailable
		} else {
			meta, err := fragmentation.LoadMetadata(ctx, pool)
			if err != nil || !meta.IsBootstrapped {
				status = http.StatusServiceUnavailable
			} else {
				resp.Bootstrapped = true
			}
		}

		httpx.WriteJSON(w, status, resp)
	}
}
