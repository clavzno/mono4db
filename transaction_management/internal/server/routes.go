// Package server serves the node's HTTP API and frontend.
package server

import (
	"embed"
	"io/fs"
	"net/http"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/crud"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/twopc"
)

// staticFiles holds the frontend, embedded in the binary.
//
//go:embed static
var staticFiles embed.FS

// Routes returns the handler for every endpoint the node serves. Endpoints
// whose handler is notImplemented answer 501 until they are built.
func Routes(cfg *config.Config, pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()

	// ready stays false until startup recovery and catch-up set it (Step 12).
	participant := &twopc.Participant{Self: cfg.Self, Pool: pool, Ready: new(atomic.Bool)}
	coord := crud.NewCoordinator(cfg, pool, participant)

	// User API / CRUD
	mux.HandleFunc("GET /api/stops/{stop_id}", crud.HandleGetStop(cfg, pool))
	mux.HandleFunc("GET /api/stops", crud.HandleGetStops(cfg, pool))
	mux.HandleFunc("POST /api/stops", crud.HandleCreateStop(coord))
	mux.HandleFunc("PUT /api/stops/{stop_id}", crud.HandleUpdateStop(coord))
	mux.HandleFunc("DELETE /api/stops/{stop_id}", crud.HandleDeleteStop(coord))

	// Inter-node Communication
	//	- Health checks
	//	- Local-only read forwarding
	//	- 2-phase commit
	//	- Site reintegration
	mux.HandleFunc("GET /internal/health", health(cfg, pool))
	mux.HandleFunc("GET /internal/stops/{stop_id}", crud.HandleInternalGetStop(pool))
	mux.HandleFunc("GET /internal/stops", crud.HandleInternalGetStops(pool))
	mux.HandleFunc("POST /internal/2pc/prepare", notImplemented)
	mux.HandleFunc("POST /internal/2pc/commit", notImplemented)
	mux.HandleFunc("POST /internal/2pc/abort", notImplemented)
	mux.HandleFunc("GET /internal/2pc/status/{gid}", notImplemented)
	mux.HandleFunc("GET /internal/log", notImplemented)
	mux.HandleFunc("GET /internal/snapshot", notImplemented)

	// Startup / Bootstrapping
	// 	- Initial fragmentation
	mux.HandleFunc("POST /admin/bootstrap", fragmentation.HandleBootstrap(cfg, pool))
	mux.HandleFunc("POST /internal/bootstrap/meta", fragmentation.HandleBootstrapMeta(cfg, pool))
	mux.HandleFunc("POST /internal/bootstrap/rows", fragmentation.HandleBootstrapRows(pool))

	// Frontend
	static, _ := fs.Sub(staticFiles, "static")
	mux.Handle("/", http.FileServer(http.FS(static)))
	return mux
}

// notImplemented stands in for a handler that has not been written yet.
func notImplemented(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "not implemented", http.StatusNotImplemented)
}
