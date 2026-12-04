package crud

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms"
)

// QueryStopByID fetches a single stop from this node's local database by
// stop_id. Returns pgx.ErrNoRows if the row is not present locally.
func QueryStopByID(ctx context.Context, pool *pgxpool.Pool, stopID int64) (ddbms.Row, error) {
	rows, err := pool.Query(ctx, queryStopByID, stopID)

	if err != nil {
		return ddbms.Row{}, err
	}

	return pgx.CollectOneRow(rows, pgx.RowToStructByName[ddbms.Row])
}

// QueryStopsByStation fetches all stops for stationCode from this node's
// local database, ordered by stop_id. Returns an empty non-nil slice if
// no rows match.
func QueryStopsByStation(ctx context.Context, pool *pgxpool.Pool, stationCode string) ([]ddbms.Row, error) {
	rows, err := pool.Query(ctx, queryStopsByStation, stationCode)

	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowToStructByName[ddbms.Row])
}

// for RouteInfo and EditRouteTime pages
// QueryRouteStops fetches all stop rows on this node, including unset times
// Those that call this determine the order after gathering the rows they need
func QueryRouteStops(ctx context.Context, pool *pgxpool.Pool) ([]ddbms.Row, error) {
	rows, err := pool.Query(ctx, queryRouteStops)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowToStructByName[ddbms.Row])
}

// QueryInsertStop inserts row into this node's local stop table within tx
// and returns the inserted row. Accepts a pgx.Tx so 2PC Phase 1 can run it
// inside a prepared transaction.
func QueryInsertStop(ctx context.Context, tx pgx.Tx, row ddbms.Row) (ddbms.Row, error) {
	rows, err := tx.Query(ctx, queryInsertStop, row.StopID, row.RdtID, row.ArrivalTime, row.DepartureTime, row.StationCode)

	if err != nil {
		return ddbms.Row{}, err
	}

	return pgx.CollectOneRow(rows, pgx.RowToStructByName[ddbms.Row])

}

// QueryUpdateStop updates an existing row in this node's local stop table
// within tx and returns the updated row, or pgx.ErrNoRows if stop_id does
// not exist locally.
func QueryUpdateStop(ctx context.Context, tx pgx.Tx, row ddbms.Row) (ddbms.Row, error) {
	rows, err := tx.Query(ctx, queryUpdateStop, row.StopID, row.RdtID, row.ArrivalTime, row.DepartureTime, row.StationCode)

	if err != nil {
		return ddbms.Row{}, err
	}

	return pgx.CollectOneRow(rows, pgx.RowToStructByName[ddbms.Row])
}

// QueryDeleteStop deletes the row with stopID from this node's local stop
// table within tx. Returns pgx.ErrNoRows if no row was deleted.
func QueryDeleteStop(ctx context.Context, tx pgx.Tx, stopID int64) error {
	tag, err := tx.Exec(ctx, queryDeleteStop, stopID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
