package server

import (
	"context"
	"errors"
	"log"
	"time"

	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/recovery"
	"transaction_management/internal/ddbms/replication"
)

// startupRetry is the pause between attempts of a startup step.
const startupRetry = time.Second

// Run performs the restart procedure and then keeps the node current until ctx
// is done. Start it after the HTTP server is listening, so that peers get 503
// instead of connection errors and the status endpoint is reachable while this
// node recovers.
func (s *Server) Run(ctx context.Context) {
	cfg, pool := s.node.Cfg, s.node.Pool

	if !retry(ctx, "load metadata", func() error {
		_, err := fragmentation.RequireBootstrapped(ctx, pool)
		return err
	}) {
		return
	}

	var pending []recovery.Pending
	if !retry(ctx, "load coordinator log", func() (err error) {
		pending, err = recovery.LoadPending(ctx, s.coordinator)
		return err
	}) {
		return
	}
	recovery.RecoverCoordinator(s.coordinator, pending)

	if unresolved, err := recovery.ResolveInDoubt(ctx, pool, cfg); err != nil || len(unresolved) > 0 {
		log.Printf("in doubt: %v, err=%v (retrying later)", unresolved, err)
	}
	go recovery.RetryInDoubt(ctx, pool, cfg)

	puller := &replication.Puller{Cfg: cfg, Pool: pool}
	if err := puller.CatchUp(ctx); err != nil {
		return
	}
	s.node.Ready.Store(true)
	log.Printf("node %s is caught up and healthy", cfg.Self.Name())
	puller.Run(ctx, s.node.Ready)
}

// retry calls step until it succeeds, and reports false if ctx ends first.
func retry(ctx context.Context, name string, step func() error) bool {
	last := ""
	for {
		err := step()
		if err == nil {
			return true
		}
		if !errors.Is(err, fragmentation.ErrNotBootstrapped) && err.Error() != last {
			log.Printf("%s: %v (retrying)", name, err)
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(startupRetry):
		}
	}
}
