package crud

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms"
)

// QueryStopByID fetches a single stop from this Node's local database
// by stop_id. Returns pgx.ErrNoRows if the row is not present locally.
func QueryStopByID(ctx context.Context, pool *pgxpool.Pool, stopID int64) (ddbms.Row, error) {
	// use queryStopByID in crud/queries.go
	return ddbms.Row{}, errors.New("not implemented")
}

// QueryStopsByStation fetches all stops for stationCode from this
// node's local database, ordered by stop_id. Returns an empty non-nil
// slice if no rows match.
func QueryStopsByStation(ctx context.Context, pool *pgxpool.Pool, stationCode string) ([]ddbms.Row, error) {
	// use queryStopsByStation in crud/queries.go
	return nil, errors.New("not implemented")
}
