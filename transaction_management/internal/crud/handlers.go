package crud

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/httpx"
)

// writeError maps domain and database errors to their HTTP status codes
// and writes a JSON error response.
func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, pgx.ErrNoRows):
		status = http.StatusNotFound
	case errors.Is(err, ErrAborted):
		status = http.StatusConflict
	case errors.Is(err, ErrNotBootstrapped), errors.Is(err, ErrUnavailable),
		errors.Is(err, twopc.ErrNotReady):
		status = http.StatusServiceUnavailable
	}
	httpx.WriteJSON(w, status, map[string]string{"error": err.Error()})
}

// decodeStopInput decodes and validates a StopInput JSON request body.
func decodeStopInput(r *http.Request) (StopInput, error) {
	var in StopInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return StopInput{}, errors.New("invalid JSON body: " + err.Error())
	}
	if in.RdtID <= 0 {
		return StopInput{}, errors.New("rdt_id must be > 0")
	}
	if in.StationCode == "" {
		return StopInput{}, errors.New("station_code is required")
	}
	if in.HoldMS < 0 {
		return StopInput{}, errors.New("hold_ms must be >= 0")
	}
	return in, nil
}

// HandleGetStop serves GET /api/stops/{stop_id}.
// Parses stop_id (400 if invalid), calls RouteStopByID, and maps:
//   - nil                : 200 with StopResponse
//   - ErrNotFound        : 404
//   - ErrNotBootstrapped : 503
//   - ErrUnavailable     : 503
func HandleGetStop(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		resp, err := RouteStopByID(r.Context(), n, stopID)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleGetStops serves GET /api/stops?station_code=:code.
// Validates non-empty station_code (400 if missing), calls RouteStopsByStation,
// and maps nil -> 200 with StopsResponse, ErrNotBootstrapped/ErrUnavailable -> 503.
func HandleGetStops(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stationCode := r.URL.Query().Get("station_code")
		if stationCode == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "station_code query parameter is required"})
			return
		}

		resp, err := RouteStopsByStation(r.Context(), n, stationCode)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// for RouteInfo and EditRouteTime pages
// HandleGetRoutes calls the router to get the complete route list and returns the routes grouped by rdt_id
func HandleGetRoutes(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		response, err := RouteAllRoutes(r.Context(), n)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, response)
	}
}

// HandleCreateStop serves POST /api/stops.
// Decodes and validates StopInput (400 if invalid), calls RouteCreateStop,
// and returns 201 Created with WriteResponse on success.
func HandleCreateStop(coord *twopc.Coordinator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		in, err := decodeStopInput(r)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		resp, err := RouteCreateStop(r.Context(), coord, in)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusCreated, resp)
	}
}

// HandleUpdateStop serves PUT /api/stops/{stop_id}.
// Parses stop_id and StopInput (400 if invalid), calls RouteUpdateStop,
// and returns 200 OK with WriteResponse on success.
func HandleUpdateStop(coord *twopc.Coordinator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		in, err := decodeStopInput(r)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		resp, err := RouteUpdateStop(r.Context(), coord, stopID, in)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleDeleteStop serves DELETE /api/stops/{stop_id}.
// Parses stop_id and optional hold_ms query parameter (400 if invalid),
// calls RouteDeleteStop, and returns 200 OK with WriteResponse on success.
func HandleDeleteStop(coord *twopc.Coordinator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		var holdMS int
		if rawHold := r.URL.Query().Get("hold_ms"); rawHold != "" {
			holdMS, err = strconv.Atoi(rawHold)
			if err != nil || holdMS < 0 {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "hold_ms must be a non-negative integer"})
				return
			}
		}

		resp, err := RouteDeleteStop(r.Context(), coord, stopID, holdMS)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// HandleInternalGetStop serves GET /internal/stops/{stop_id} (local-only, never forwards).
// Calls QueryStopByID and returns 200 with ddbms.Row, 404 on pgx.ErrNoRows, or 400/500.
func HandleInternalGetStop(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !n.Ready.Load() {
			writeError(w, twopc.ErrNotReady)
			return
		}

		stopID, err := strconv.ParseInt(r.PathValue("stop_id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid stop_id"})
			return
		}

		row, err := QueryStopByID(r.Context(), n.Pool, stopID)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, row)
	}
}

// HandleInternalGetStops serves GET /internal/stops?station_code=:code (local-only, never forwards).
// Calls QueryStopsByStation and returns 200 with []ddbms.Row, or 400/500.
func HandleInternalGetStops(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !n.Ready.Load() {
			writeError(w, twopc.ErrNotReady)
			return
		}

		stationCode := r.URL.Query().Get("station_code")
		if stationCode == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "station_code query parameter is required"})
			return
		}

		rows, err := QueryStopsByStation(r.Context(), n.Pool, stationCode)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, rows)
	}
}

// for RouteInfo and EditRouteTime pages
// HandleInternalGetRoutes reads raw stop rows from the receiving node's db
// other nodes use it to gather route data and never forwards the req
func HandleInternalGetRoutes(n Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := queryLocalRouteStops(r.Context(), n)
		if err != nil {
			writeError(w, err)
			return
		}

		httpx.WriteJSON(w, http.StatusOK, rows)
	}
}
