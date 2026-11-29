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
// in a single atomic statement using unnest, skipping any stop_id
// that already exists.
func InsertRowsToSelf(ctx context.Context, pool *pgxpool.Pool, rows []ddbms.Row) error {
	if len(rows) == 0 {
		return nil
	}

	n := len(rows)
	stopIDs := make([]int64, n)
	rdtIDs := make([]int64, n)
	arrivalTimes := make([]*time.Time, n)
	departureTimes := make([]*time.Time, n)
	stationCodes := make([]string, n)

	for i, row := range rows {
		stopIDs[i] = row.StopID
		rdtIDs[i] = row.RdtID
		arrivalTimes[i] = row.ArrivalTime
		departureTimes[i] = row.DepartureTime
		stationCodes[i] = row.StationCode
	}

	if _, err := pool.Exec(
		ctx,
		queryInsertStopBatch,
		stopIDs,
		rdtIDs,
		arrivalTimes,
		departureTimes,
		stationCodes,
	); err != nil {
		return fmt.Errorf("insert %d stop rows: %w", n, err)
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
//
// If C is already marked bootstrapped (which happens last, after both leaves
// have succeeded), Bootstrap returns the existing summary without resetting
// bootstrapped to false or re-streaming rows.
func Bootstrap(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool) (BootstrapResult, error) {
	if !cfg.Self.IsCentral() {
		return BootstrapResult{}, fmt.Errorf("bootstrap must run on central node, got %s", cfg.Self)
	}

	existing, err := LoadMetadata(ctx, pool)
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("load existing metadata on C: %w", err)
	}
	if existing.IsBootstrapped {
		var rowsA, rowsB int64
		if err := pool.QueryRow(ctx, queryCountFragments, existing.S0).Scan(&rowsA, &rowsB); err != nil {
			return BootstrapResult{}, fmt.Errorf("count existing fragments on C: %w", err)
		}
		return BootstrapResult{
			S0:     existing.S0,
			IDBase: existing.IDBase,
			RowsA:  rowsA,
			RowsB:  rowsB,
		}, nil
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
