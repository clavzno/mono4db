package fragmentation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
)

const (
	// bootstrapBatchSize is the maximum number of stop rows sent per
	// POST /internal/bootstrap/rows request while streaming fragments.
	bootstrapBatchSize = 5000

	// bootstrapHTTPTimeout is the per-request HTTP timeout used by C
	// when sending metadata or a row batch to a leaf node.
	bootstrapHTTPTimeout = 30 * time.Second
)

// BootstrapResult is the JSON summary returned by POST /admin/bootstrap
// once initial fragmentation has succeeded.
type BootstrapResult struct {
	S0     string `json:"s0"`
	IDBase int64  `json:"id_base"`
	RowsA  int64  `json:"rows_a"`
	RowsB  int64  `json:"rows_b"`
}

// ComputeSplit queries C's stop table to compute the horizontal
// fragmentation boundary s0 (row-weighted median station_code in byte
// order) and idBase (the smallest multiple of 3 above max(stop_id)).
// It returns an error wrapping pgx.ErrNoRows if the stop table is empty.
func ComputeSplit(ctx context.Context, pool *pgxpool.Pool) (s0 *string, idBase *int64, err error) {
	row := pool.QueryRow(ctx, queryComputeS0)
	err = row.Scan(&s0)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("compute s0: stop table is empty: %w", err)
		}
		return nil, nil, fmt.Errorf("compute s0: %w", err)
	}

	row = pool.QueryRow(ctx, queryComputeIDBase)
	err = row.Scan(&idBase)
	if err != nil {
		return nil, nil, fmt.Errorf("compute id_base: %w", err)
	}

	return
}

// InsertRowsToSelf inserts a batch of Rows into this Node's table
// in a single local transaction, skipping any stop_id that already
// exists.
func InsertRowsToSelf(ctx context.Context, pool *pgxpool.Pool, rows []ddbms.Row) error {
	if len(rows) == 0 {
		return nil
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin insert rows tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var queryBatch pgx.Batch
	for _, row := range rows {
		queryBatch.Queue(
			queryInsertStop,
			row.StopID,
			row.RdtID,
			row.ArrivalTime,
			row.DepartureTime,
			row.StationCode,
		)
	}

	br := tx.SendBatch(ctx, &queryBatch)
	for i := range rows {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("insert stop row %d (stop_id=%d): %w", i, rows[i].StopID, err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("close insert rows batch: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit insert rows tx: %w", err)
	}

	return nil
}

// streamFragment reads leaf's fragment from C's stop table in keyset-paginated
// batches ordered by stop_id and sends each batch to leafURL via sendRows.
// It returns the total number of rows sent.
func streamFragment(
	ctx context.Context,
	pool *pgxpool.Pool,
	client *http.Client,
	leaf config.NodeID,
	leafURL string,
	s0 string,
) (int64, error) {
	var query string
	switch leaf {
	case config.LeafA:
		query = querySelectFragmentA
	case config.LeafB:
		query = querySelectFragmentB
	default:
		return 0, fmt.Errorf("stream fragment: invalid leaf %s", leaf)
	}

	var (
		lastID int64 = math.MinInt64
		total  int64
	)

	for {
		rows, err := pool.Query(ctx, query, s0, lastID, bootstrapBatchSize)
		if err != nil {
			return total, fmt.Errorf("query fragment %s after stop_id %d: %w", leaf.Name(), lastID, err)
		}

		batch := make([]ddbms.Row, 0, bootstrapBatchSize)
		for rows.Next() {
			var r ddbms.Row
			if err := rows.Scan(&r.StopID, &r.RdtID, &r.ArrivalTime, &r.DepartureTime, &r.StationCode); err != nil {
				rows.Close()
				return total, fmt.Errorf("scan fragment %s row: %w", leaf.Name(), err)
			}
			batch = append(batch, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return total, fmt.Errorf("iterate fragment %s rows: %w", leaf.Name(), err)
		}

		if len(batch) == 0 {
			break
		}

		if err := sendRows(ctx, client, leafURL, batch); err != nil {
			return total, fmt.Errorf("send batch to %s: %w", leaf.Name(), err)
		}

		lastID = batch[len(batch)-1].StopID
		total += int64(len(batch))

		if len(batch) < bootstrapBatchSize {
			break
		}
	}

	return total, nil
}

// Bootstrap runs the one-time initial fragmentation from the central node C:
// it computes s0 and id_base, distributes initial metadata to all nodes,
// streams each leaf's horizontal fragment in batches, and marks every node
// as bootstrapped.
func Bootstrap(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (BootstrapResult, error) {
	if !cfg.Self.IsCentral() {
		return BootstrapResult{}, fmt.Errorf("bootstrap must run on central node, got %s", cfg.Self)
	}

	s0, idBase, err := ComputeSplit(ctx, pool)
	if err != nil {
		return BootstrapResult{}, err
	}

	client := &http.Client{Timeout: bootstrapHTTPTimeout}
	leaves := []config.NodeID{config.LeafA, config.LeafB}

	meta := Metadata{
		S0:             *s0,
		IDBase:         *idBase,
		IsBootstrapped: false,
	}

	if err := ApplyMetadata(ctx, pool, cfg.Self, meta); err != nil {
		return BootstrapResult{}, fmt.Errorf("apply initial metadata on C: %w", err)
	}
	for _, leaf := range leaves {
		if err := sendMeta(ctx, client, cfg.URLs[leaf], meta); err != nil {
			return BootstrapResult{}, fmt.Errorf("send initial metadata to %s: %w", leaf.Name(), err)
		}
	}

	rowsA, err := streamFragment(ctx, pool, client, config.LeafA, cfg.URLs[config.LeafA], meta.S0)
	if err != nil {
		return BootstrapResult{}, err
	}
	rowsB, err := streamFragment(ctx, pool, client, config.LeafB, cfg.URLs[config.LeafB], meta.S0)
	if err != nil {
		return BootstrapResult{}, err
	}

	meta.IsBootstrapped = true
	for _, leaf := range leaves {
		if err := sendMeta(ctx, client, cfg.URLs[leaf], meta); err != nil {
			return BootstrapResult{}, fmt.Errorf("finalize metadata on %s: %w", leaf.Name(), err)
		}
	}
	if err := ApplyMetadata(ctx, pool, cfg.Self, meta); err != nil {
		return BootstrapResult{}, fmt.Errorf("finalize metadata on C: %w", err)
	}

	return BootstrapResult{
		S0:     meta.S0,
		IDBase: meta.IDBase,
		RowsA:  rowsA,
		RowsB:  rowsB,
	}, nil
}
