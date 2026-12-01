package replication

import (
	"context"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/httpx"
)

// Page returns up to pageSize entries for dest with seq > after, in seq order.
// It returns an empty, non-nil slice when there are none.
func Page(ctx context.Context, pool *pgxpool.Pool, dest config.NodeID, after int64) ([]Entry, error) {
	rows, err := pool.Query(ctx, queryPage, string(dest), after, pageSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Entry])
}

// HandleLog serves GET /internal/log?dest=:d&after=:seq. It answers even while
// this node is catching up, so that two recovering nodes can't block each
// other.
func HandleLog(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dest := config.NodeID(r.URL.Query().Get("dest"))
		after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if !dest.Valid() || err != nil || after < 0 {
			http.Error(w, "need a valid dest and after", http.StatusBadRequest)
			return
		}
		entries, err := Page(r.Context(), pool, dest, after)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, entries)
		go trim(pool, dest, after)
	}
}

// trim deletes the entries dest has acknowledged (seq <= upTo). A prepared
// transaction may hold the table's EXCLUSIVE lock, so it gives up quickly;
// the next pull tries again.
func trim(pool *pgxpool.Pool, dest config.NodeID, upTo int64) {
	ctx, cancel := context.WithTimeout(context.Background(), trimTimeout)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, querySetTrimTimeout); err != nil {
		return
	}
	if _, err := tx.Exec(ctx, queryTrim, string(dest), upTo); err != nil {
		return
	}
	_ = tx.Commit(ctx)
}
