package crud

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/twopc"
)

func stopPath(prefix string, id int64) string {
	return prefix + "/stops/" + strconv.FormatInt(id, 10)
}

// apiMux routes the user API as package server does.
func apiMux(n Node, coord *twopc.Coordinator) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stops/{stop_id}", HandleGetStop(n))
	mux.HandleFunc("GET /api/stops", HandleGetStops(n))
	mux.HandleFunc("POST /api/stops", HandleCreateStop(coord))
	mux.HandleFunc("PUT /api/stops/{stop_id}", HandleUpdateStop(coord))
	mux.HandleFunc("DELETE /api/stops/{stop_id}", HandleDeleteStop(coord))
	mux.HandleFunc("GET /internal/stops/{stop_id}", HandleInternalGetStop(n))
	mux.HandleFunc("GET /internal/stops", HandleInternalGetStops(n))
	return mux
}

func serve(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(testCtx(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, contains string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d (body %s)", rec.Code, status, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body, err)
	}
	if body["error"] == "" || !strings.Contains(body["error"], contains) {
		t.Errorf("error = %q, want it to contain %q", body["error"], contains)
	}
}

// Invalid input is rejected before the node or coordinator is touched, so both
// are empty here.
func TestHandlersRejectBadInput(t *testing.T) {
	mux := apiMux(Node{}, nil)
	const valid = `{"rdt_id":1,"station_code":"ASD"}`

	bodies := []struct{ name, body, want string }{
		{"empty body", ``, "invalid JSON body"},
		{"malformed", `{"rdt_id":`, "invalid JSON body"},
		{"wrong type", `{"rdt_id":"1","station_code":"ASD"}`, "invalid JSON body"},
		{"array", `[]`, "invalid JSON body"},
		{"bad timestamp", `{"rdt_id":1,"station_code":"ASD","arrival_time":"yesterday"}`, "invalid JSON body"},
		{"null body", `null`, "rdt_id"},
		{"missing rdt_id", `{"station_code":"ASD"}`, "rdt_id"},
		{"zero rdt_id", `{"rdt_id":0,"station_code":"ASD"}`, "rdt_id"},
		{"negative rdt_id", `{"rdt_id":-1,"station_code":"ASD"}`, "rdt_id"},
		{"missing station_code", `{"rdt_id":1}`, "station_code"},
		{"empty station_code", `{"rdt_id":1,"station_code":""}`, "station_code"},
		{"negative hold_ms", `{"rdt_id":1,"station_code":"ASD","hold_ms":-1}`, "hold_ms"},
		{"non-integer hold_ms", `{"rdt_id":1,"station_code":"ASD","hold_ms":1.5}`, "invalid JSON body"},
	}
	for _, tc := range bodies {
		for _, ep := range []struct{ method, target string }{
			{http.MethodPost, "/api/stops"},
			{http.MethodPut, "/api/stops/1"},
		} {
			t.Run(ep.method+" "+tc.name, func(t *testing.T) {
				wantError(t, serve(t, mux, ep.method, ep.target, tc.body), http.StatusBadRequest, tc.want)
			})
		}
	}

	for _, id := range []string{"abc", "1.5", "0x10", "9223372036854775808"} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			t.Run(method+" stop_id "+id, func(t *testing.T) {
				wantError(t, serve(t, mux, method, "/api/stops/"+id, valid), http.StatusBadRequest, "invalid stop_id")
			})
		}
	}

	for _, hold := range []string{"-1", "abc", "1.5", "9223372036854775808"} {
		t.Run("DELETE hold_ms "+hold, func(t *testing.T) {
			wantError(t, serve(t, mux, http.MethodDelete, "/api/stops/1?hold_ms="+hold, ""), http.StatusBadRequest, "hold_ms")
		})
	}

	for _, target := range []string{"/api/stops", "/api/stops?station_code=", "/api/stops?station=ASD"} {
		t.Run("GET "+target, func(t *testing.T) {
			wantError(t, serve(t, mux, http.MethodGet, target, ""), http.StatusBadRequest, "station_code")
		})
	}
}

func TestDecodeStopInput(t *testing.T) {
	body := `{"rdt_id":7,"station_code":"ASD","arrival_time":"2025-11-01T10:00:00Z",` +
		`"departure_time":null,"hold_ms":5,"stop_id":99}`
	in, err := decodeStopInput(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	if in.RdtID != 7 || in.StationCode != "ASD" || in.HoldMS != 5 || in.DepartureTime != nil {
		t.Errorf("decoded %+v", in)
	}
	if in.ArrivalTime == nil || in.ArrivalTime.Hour() != 10 {
		t.Errorf("arrival_time = %v, want 10:00", in.ArrivalTime)
	}
	// Users never supply stop_id.
	if row := rowFromInput(0, in); row.StopID != 0 {
		t.Errorf("stop_id from body was used: %d", row.StopID)
	}
}

func TestWriteErrorStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"not found", ErrNotFound, http.StatusNotFound},
		{"no rows", pgx.ErrNoRows, http.StatusNotFound},
		{"aborted", ErrAborted, http.StatusConflict},
		{"twopc aborted", twopc.ErrAborted, http.StatusConflict},
		{"not bootstrapped", ErrNotBootstrapped, http.StatusServiceUnavailable},
		{"fragmentation not bootstrapped", fragmentation.ErrNotBootstrapped, http.StatusServiceUnavailable},
		{"unavailable", ErrUnavailable, http.StatusServiceUnavailable},
		{"twopc unavailable", twopc.ErrUnavailable, http.StatusServiceUnavailable},
		{"not ready", twopc.ErrNotReady, http.StatusServiceUnavailable},
		{"other", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range tests {
		wrapped := fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", tc.err))
		for name, err := range map[string]error{tc.name: tc.err, tc.name + " wrapped": wrapped} {
			t.Run(name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				writeError(rec, err)
				wantError(t, rec, tc.want, err.Error())
			})
		}
	}
}
