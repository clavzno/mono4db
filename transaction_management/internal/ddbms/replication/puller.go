package replication

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/httpx"
)

// client carries GET /internal/log.
var client = &http.Client{Timeout: requestTimeout}

// Puller catches this node up from its sources (see fragmentation.Sources).
// Its methods must not run concurrently with each other.
type Puller struct {
	Cfg  *config.Config
	Pool *pgxpool.Pool
}

// CatchUp blocks until every source has returned an empty page, retrying on
// errors. Only after it returns may the node report healthy. It returns an
// error only if ctx is cancelled.
func (p *Puller) CatchUp(ctx context.Context) error {
	for _, src := range fragmentation.Sources(p.Cfg.Self) {
		last := ""
		for {
			err := p.PullFrom(ctx, src)
			if err == nil {
				break
			}
			if err.Error() != last { // don't repeat the same message
				log.Printf("catch up from %s: %v (retrying)", src.Name(), err)
				last = err.Error()
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryInterval):
			}
		}
	}
	return nil
}

// Run keeps a caught-up node current until ctx is done. Every PullInterval it
// pulls entries logged just before the node reported healthy.
//
// If the node's own database stops answering, peers start logging for it, so
// Run clears ready and catches up again once the database is back.
func (p *Puller) Run(ctx context.Context, ready *atomic.Bool) {
	ticker := time.NewTicker(PullInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, retryInterval)
		err := p.Pool.Ping(pingCtx)
		cancel()
		switch {
		case err != nil:
			ready.Store(false)
		case !ready.Load():
			if p.CatchUp(ctx) == nil {
				ready.Store(true)
			}
		default:
			for _, src := range fragmentation.Sources(p.Cfg.Self) {
				_ = p.PullFrom(ctx, src)
			}
		}
	}
}

// PullFrom applies pages from one source until one comes back empty.
func (p *Puller) PullFrom(ctx context.Context, source config.NodeID) error {
	for {
		var after int64
		err := p.Pool.QueryRow(ctx, queryPosition, string(source)).Scan(&after)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no replication position for %s: node was not bootstrapped properly", source.Name())
		}
		if err != nil {
			return err
		}
		entries, err := p.fetchPage(ctx, source, after)
		if err != nil || len(entries) == 0 {
			return err
		}
		for _, e := range entries {
			if err := ApplyEntry(ctx, p.Pool, source, e); err != nil {
				return fmt.Errorf("apply entry %d: %w", e.Seq, err)
			}
		}
	}
}

// fetchPage gets one page for this node from source.
func (p *Puller) fetchPage(ctx context.Context, source config.NodeID, after int64) ([]Entry, error) {
	url := fmt.Sprintf("%s/internal/log?dest=%s&after=%d",
		strings.TrimRight(p.Cfg.URLs[source], "/"), p.Cfg.Self, after)
	var entries []Entry
	status, err := httpx.GetJSON(ctx, client, url, &entries)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("get %s: status %d", url, status)
	}
	return entries, nil
}

// ApplyEntry applies one entry and advances the position for source in the same
// transaction, so a crash never skips or repeats an entry.
func ApplyEntry(ctx context.Context, pool *pgxpool.Pool, source config.NodeID, e Entry) error {
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	return pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, querySetApplyTimeout); err != nil {
			return err
		}
		var err error
		switch e.Op {
		case EntryUpsert:
			_, err = tx.Exec(ctx, queryUpsert, e.Payload)
		case EntryDelete:
			_, err = tx.Exec(ctx, queryDelete, e.StopID)
		default:
			err = fmt.Errorf("unknown entry op %q", e.Op)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, queryAdvance, string(source), e.Seq)
		return err
	})
}
