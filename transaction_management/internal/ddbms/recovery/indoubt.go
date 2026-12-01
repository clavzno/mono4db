package recovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/httpx"
)

// client carries status requests to coordinators.
var client = &http.Client{Timeout: statusTimeout}

// ResolveInDoubt asks each prepared transaction's coordinator what it decided
// and acts on it. It returns the gids it couldn't resolve yet.
//
// Transactions this node coordinated are skipped: RecoverCoordinator and the
// running Coordinator own those.
func ResolveInDoubt(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config) ([]string, error) {
	rows, err := pool.Query(ctx, queryPreparedGIDs)
	if err != nil {
		return nil, fmt.Errorf("list prepared transactions: %w", err)
	}
	gids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list prepared transactions: %w", err)
	}

	var unresolved []string
	var errs []error
	for _, gid := range gids {
		site, _, _ := strings.Cut(gid, "-")
		coordinator := config.NodeID(site)
		if !coordinator.Valid() || coordinator == cfg.Self {
			continue
		}
		state, ok := askStatus(ctx, cfg.URLs[coordinator], gid)
		var err error
		switch {
		case ok && state == twopc.StateCommit:
			err = concurrency.CommitPrepared(ctx, pool, gid)
		case ok && (state == twopc.StateAbort || state == twopc.StateDone):
			err = concurrency.RollbackPrepared(ctx, pool, gid)
		default: // no answer, started, or a state we don't know: wait
			unresolved = append(unresolved, gid)
		}
		if err != nil {
			unresolved = append(unresolved, gid)
			errs = append(errs, fmt.Errorf("resolve %s: %w", gid, err))
		}
	}
	return unresolved, errors.Join(errs...)
}

// RetryInDoubt calls ResolveInDoubt every RetryInterval until ctx is done.
// Transactions that are mid-2PC are left alone, because their coordinator
// answers started.
func RetryInDoubt(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config) {
	ticker := time.NewTicker(RetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = ResolveInDoubt(ctx, pool, cfg)
		}
	}
}

// askStatus asks a coordinator for gid's state. ok is false when no answer
// could be obtained. A 404 is returned as (abort, true): presumed abort.
func askStatus(ctx context.Context, baseURL, gid string) (state twopc.State, ok bool) {
	var resp StatusResponse
	status, err := httpx.GetJSON(ctx, client,
		strings.TrimRight(baseURL, "/")+"/internal/2pc/status/"+gid, &resp)
	switch {
	case err != nil:
		return "", false
	case status == http.StatusNotFound:
		return twopc.StateAbort, true
	case status == http.StatusOK:
		return resp.State, true
	}
	return "", false
}
