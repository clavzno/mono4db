package recovery

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/testutil"
)

// getStatus calls HandleStatus through a mux, as the server routes it.
func getStatus(t *testing.T, pool *pgxpool.Pool, gid string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/2pc/status/{gid}", HandleStatus(pool))
	req := httptest.NewRequest(http.MethodGet, "/internal/2pc/status/"+gid, nil).WithContext(testCtx(t))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestHandleStatus(t *testing.T) {
	pool := testutil.NewDB(t)

	for _, state := range []twopc.State{twopc.StateStarted, twopc.StateCommit, twopc.StateAbort, twopc.StateDone} {
		t.Run(string(state), func(t *testing.T) {
			gid := testutil.GID("site1")
			logEntry(t, pool, gid, state, config.Central, config.LeafA)

			rec := getStatus(t, pool, gid)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %q: %v", rec.Body, err)
			}
			if len(body) != 1 || body["state"] != string(state) {
				t.Errorf("body = %v, want only state=%s", body, state)
			}
		})
	}

	t.Run("no record is 404", func(t *testing.T) {
		if rec := getStatus(t, pool, testutil.GID("site1")); rec.Code != http.StatusNotFound {
			t.Errorf("status = %d (%s), want 404", rec.Code, rec.Body)
		}
	})
}

// A database failure must not look like "no record", which means abort.
func TestHandleStatusDatabaseErrorIs500(t *testing.T) {
	pool, err := pgxpool.New(testCtx(t), "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	t.Cleanup(pool.Close)

	rec := getStatus(t, pool, "site1-1")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) == "" {
		t.Error("500 has an empty body")
	}
}
