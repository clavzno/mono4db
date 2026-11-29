package fragmentation

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/httpx"
)

// HandleBootstrap serves POST /admin/bootstrap on the central node C.
// It returns 403 if called on a leaf node, 400 if C's stop table is
// empty, and 200 with BootstrapResult once all nodes are bootstrapped.
func HandleBootstrap(cfg *config.Config, pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !cfg.Self.IsCentral() {
			httpx.WriteJSON(w, http.StatusForbidden, map[string]string{
				"error": "bootstrap can only be started on the central node",
			})
			return
		}

		res, err := Bootstrap(r.Context(), cfg, pool)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, pgx.ErrNoRows) {
				status = http.StatusBadRequest
			}
			httpx.WriteJSON(w, status, map[string]string{"error": err.Error()})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, res)
	}
}

// HandleBootstrapMeta serves POST /internal/bootstrap/meta.
// It validates the Metadata JSON body and applies it to the local
// database via ApplyMetadata.
func HandleBootstrapMeta(cfg *config.Config, pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var m Metadata
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid metadata payload: " + err.Error()})
			return
		}
		if m.S0 == "" || m.IDBase <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "s0 must be non-empty and id_base must be > 0"})
			return
		}

		if err := ApplyMetadata(r.Context(), pool, cfg.Self, m); err != nil {
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "applied"})
	}
}

// HandleBootstrapRows serves POST /internal/bootstrap/rows.
// It decodes a batch of rows and inserts them idempotently into this
// node's stop table via InsertRowsToSelf.
func HandleBootstrapRows(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req bootstrapRowsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid rows payload: " + err.Error()})
			return
		}

		if err := InsertRowsToSelf(r.Context(), pool, req.Rows); err != nil {
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, map[string]int{"inserted": len(req.Rows)})
	}
}
