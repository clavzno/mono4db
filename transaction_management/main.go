// Command transaction_management runs the web app of one DDBMS node. The same
// binary runs on all three; the environment selects which node it is (see
// package config).
//
// # Startup
//
// main loads the configuration, opens the node's database pool, starts the HTTP
// server and then runs the restart procedure in the background (see package
// server). The node answers 503 until that finishes.
//
// # Running the cluster
//
//	uv run scripts/runner.py             start all three nodes
//	uv run scripts/crash.py crash C      kill a node
//	uv run scripts/crash.py recover C    bring it back
//	go run ./cmd/e2e                     run the course test cases
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/db"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/server"
)

const (
	shutdownTimeout = 5 * time.Second
	startupTimeout  = 5 * time.Second
)

// warmMetadataCache reads s0 into memory at startup.
func warmMetadataCache(ctx context.Context, pool *pgxpool.Pool) {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	_, err := fragmentation.RequireBootstrapped(ctx, pool)
	if err != nil && !errors.Is(err, fragmentation.ErrNotBootstrapped) {
		log.Printf("load metadata at startup: %v", err)
	}
}

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DB)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	warmMetadataCache(ctx, pool)

	node := server.New(cfg, pool)
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: node.Routes()}
	go func() {
		log.Printf("[%s] node %s listening on :%s", cfg.Self, cfg.Self.Name(), cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	go node.Run(ctx) // recovery and catch-up; the node is 503 until they finish

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
