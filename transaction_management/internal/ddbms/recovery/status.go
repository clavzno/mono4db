package recovery

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/httpx"
)

const (
	// statusTimeout bounds one status request to a coordinator.
	statusTimeout = 3 * time.Second

	// RetryInterval is how often unresolved transactions are retried.
	RetryInterval = 5 * time.Second
)

// StatusResponse is the body of GET /internal/2pc/status/{gid}.
type StatusResponse struct {
	State twopc.State `json:"state"`
}

// HandleStatus serves GET /internal/2pc/status/{gid} from this node's
// coordinator log. It works while the node is still recovering.
func HandleStatus(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var state twopc.State
		err := pool.QueryRow(r.Context(), queryStatus, r.PathValue("gid")).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "no record", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, StatusResponse{State: state})
	}
}
