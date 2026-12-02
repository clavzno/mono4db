package server

import (
	"embed"
	"io/fs"
	"net/http"

	"transaction_management/internal/crud"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/recovery"
	"transaction_management/internal/ddbms/replication"
)

// staticFiles holds the frontend, embedded in the binary.
//
//go:embed static
var staticFiles embed.FS

// Routes returns the handler for every endpoint the node serves.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	cfg, pool := s.node.Cfg, s.node.Pool

	// User API / CRUD
	mux.HandleFunc("GET /api/stops/{stop_id}", crud.HandleGetStop(s.node))
	mux.HandleFunc("GET /api/stops", crud.HandleGetStops(s.node))
	mux.HandleFunc("GET /api/routes", crud.HandleGetRoutes(s.node)) // for RouteInfo and EditRouteTime pages
	mux.HandleFunc("POST /api/routes", crud.HandleCreateRoute(s.coordinator)) // for MakeRoute page
	mux.HandleFunc("POST /api/stops", crud.HandleCreateStop(s.coordinator))
	mux.HandleFunc("PUT /api/stops/{stop_id}", crud.HandleUpdateStop(s.coordinator))
	mux.HandleFunc("DELETE /api/stops/{stop_id}", crud.HandleDeleteStop(s.coordinator))

	// Inter-node communication
	// 	- health cheecking
	// 	- local-only reads
	// 	- 2PC
	// 	- catch-up
	mux.HandleFunc("GET /internal/health", s.health)
	mux.HandleFunc("GET /internal/stops/{stop_id}", crud.HandleInternalGetStop(s.node))
	mux.HandleFunc("GET /internal/stops", crud.HandleInternalGetStops(s.node))
	mux.HandleFunc("GET /internal/routes", crud.HandleInternalGetRoutes(s.node)) // for RouteInfo and EditRouteTime pages
	s.participant.Register(mux)
	mux.HandleFunc("GET /internal/2pc/status/{gid}", recovery.HandleStatus(pool))
	mux.HandleFunc("GET /internal/log", replication.HandleLog(pool))

	// Initial fragmentation
	mux.HandleFunc("POST /admin/bootstrap", fragmentation.HandleBootstrap(cfg, pool))
	mux.HandleFunc("POST /internal/bootstrap/meta", fragmentation.HandleBootstrapMeta(cfg, pool))
	mux.HandleFunc("POST /internal/bootstrap/rows", fragmentation.HandleBootstrapRows(pool))

	// Without these, a GET on a POST-only path would reach the frontend.
	for _, path := range []string{
		"/internal/2pc/prepare", "/internal/2pc/commit", "/internal/2pc/abort",
		"/admin/bootstrap", "/internal/bootstrap/meta", "/internal/bootstrap/rows",
	} {
		mux.HandleFunc("GET "+path, postOnly)
	}

	// Frontend. GET only, so that other methods on the paths above get 405.
	static, _ := fs.Sub(staticFiles, "static")
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	return mux
}

// postOnly answers 405 for a path that only accepts POST.
func postOnly(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}
