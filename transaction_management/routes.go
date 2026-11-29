package main

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/web"
)

// routes returns the handler for every endpoint the node serves.
func routes(cfg *config.Config, pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/health", health(cfg, pool))
	mux.Handle("/", http.FileServer(http.FS(web.Static)))
	return mux
}
