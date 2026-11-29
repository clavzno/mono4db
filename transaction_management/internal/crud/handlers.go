package crud

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/httpx"
)

// writeReadError maps domain and database read errors to their HTTP status
// codes and writes a JSON error response.
func writeReadError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, pgx.ErrNoRows):
		status = http.StatusNotFound
	case errors.Is(err, ErrNotBootstrapped), errors.Is(err, ErrUnavailable):
		status = http.StatusServiceUnavailable
	}
	httpx.WriteJSON(w, status, map[string]string{"error": err.Error()})
}

// HandleGetStop serves GET /api/stops/{stop_id}.
// Parses stop_id (400 if invalid), calls RouteStopByID, and maps:
//   - nil                -> 200 with StopResponse
//   - ErrNotFound        -> 404
//   - ErrNotBootstrapped -> 503
//   - ErrUnavailable     -> 503
func HandleGetStop(cfg *config.Config, pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		resp, err := RouteStopByID(r.Context(), cfg, pool, stopID)
		if err != nil {
			writeReadError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleGetStops serves GET /api/stops?station_code=:code.
// Validates non-empty station_code (400 if missing), calls RouteStopsByStation,
// and maps nil -> 200 with StopsResponse, ErrNotBootstrapped/ErrUnavailable -> 503.
func HandleGetStops(cfg *config.Config, pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stationCode := r.URL.Query().Get("station_code")
		if stationCode == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "station_code query parameter is required"})
			return
		}

		resp, err := RouteStopsByStation(r.Context(), cfg, pool, stationCode)
		if err != nil {
			writeReadError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleInternalGetStop serves GET /internal/stops/{stop_id} (local-only, never forwards).
// Calls QueryStopByID and returns 200 with ddbms.Row, 404 on pgx.ErrNoRows, or 400/500.
func HandleInternalGetStop(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		row, err := QueryStopByID(r.Context(), pool, stopID)
		if err != nil {
			writeReadError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, row)
	}
}

// HandleInternalGetStops serves GET /internal/stops?station_code=:code (local-only, never forwards).
// Calls QueryStopsByStation and returns 200 with []ddbms.Row, or 400/500.
func HandleInternalGetStops(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stationCode := r.URL.Query().Get("station_code")
		if stationCode == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "station_code query parameter is required"})
			return
		}

		rows, err := QueryStopsByStation(r.Context(), pool, stationCode)
		if err != nil {
			writeReadError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, rows)
	}
}
