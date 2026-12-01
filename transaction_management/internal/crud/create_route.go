/** 
handles the POST /api/routes for MakeRoute
- checks the request has at elast two station codes
- checking: converts the codes to uppercase and rejects blanks
- if a leaf node receives the reqest it will forward the entire batch to central
- central will call CoordinateRoute to save all the stops together under the route id
- returns the rdt_id on success (since they're grouped together)
*/

package crud

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/httpx"
)

// MakeRoute sends the station codes for the entire route in one request
type createRouteInput struct {
	StationCodes []string `json:"station_codes"`
}

// The response wraps the new route ID in the API's data field
type createRouteResponse struct {
	Data createdRoute `json:"data"`
}

type createdRoute struct {
	RdtID int64 `json:"rdt_id"`
}

// Bound how long a leaf waits for central to handle a batch.
var routeWriteClient = &http.Client{Timeout: 60 * time.Second}

// for MakeRoute page
// HandleCreateRoute validates the station list and sends the batch to central.
func HandleCreateRoute(coord *twopc.Coordinator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input createRouteInput
		// Limit the JSON body to 4 KiB before decoding.
		body := http.MaxBytesReader(w, r.Body, 4096)
		if err := json.NewDecoder(body).Decode(&input); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid route body"})
			return
		}

		// A route needs at least two stops.
		if len(input.StationCodes) < 2 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "a route needs at least two stops"})
			return
		}
		// Trim and uppercase each code before checking for blank inputs.
		for i, code := range input.StationCodes {
			input.StationCodes[i] = strings.ToUpper(strings.TrimSpace(code))
			if input.StationCodes[i] == "" {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "station codes must not be blank"})
				return
			}
		}

		// Central assigns the shared route ID and coordinates the batch.
		if !coord.Cfg.Self.IsCentral() {
			forwardCreateRoute(w, r, coord.Cfg.URLs[config.Central], input)
			return
		}

		id, err := coord.CoordinateRoute(r.Context(), input.StationCodes)
		if err != nil {
			writeError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, createRouteResponse{Data: createdRoute{RdtID: id}})
	}
}

// for MakeRoute page
// forwardCreateRoute sends the validated batch to central on behalf of a leaf.
func forwardCreateRoute(w http.ResponseWriter, r *http.Request, centralURL string, input createRouteInput) {
	body, err := json.Marshal(input)
	if err != nil {
		writeError(w, err)
		return
	}

	// Use the same endpoint on central and carry over the request context.
	url := strings.TrimRight(centralURL, "/") + "/api/routes"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		writeError(w, ErrUnavailable)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	response, err := routeWriteClient.Do(req)
	if err != nil {
		writeError(w, ErrUnavailable)
		return
	}
	defer response.Body.Close()

	// Return central's status and body so the form receives its result or error.
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}
