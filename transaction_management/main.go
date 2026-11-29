// Command transaction_management runs the web app of one DDBMS node. The
// node it runs is selected by the environment; see config.Load.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/db"
	"transaction_management/internal/server"
)

const shutdownTimeout = 5 * time.Second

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

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: server.Routes(cfg, pool)}
	go func() {
		log.Printf("[%s] node %s listening on :%s", cfg.Self, cfg.Self.Name(), cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
