package fragmentation

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
)

func TestNodeInsertOffset(t *testing.T) {
	tests := []struct {
		id   config.NodeID
		want int64
	}{
		{config.Central, 1},
		{config.LeafA, 2},
		{config.LeafB, 3},
	}

	seenMod := make(map[int64]config.NodeID)
	for _, tc := range tests {
		got := NodeInsertOffset(tc.id)
		if got != tc.want {
			t.Errorf("NodeInsertOffset(%q) = %d, want %d", tc.id, got, tc.want)
		}
		// Verify all three nodes produce distinct residues mod 3.
		rem := got % 3
		if prev, dup := seenMod[rem]; dup {
			t.Errorf("nodes %q and %q collide mod 3 (rem=%d)", prev, tc.id, rem)
		}
		seenMod[rem] = tc.id
	}

	t.Run("panics on unknown node", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic for unknown node, got nil")
			}
		}()
		_ = NodeInsertOffset(config.NodeID("site99"))
	})
}

func TestOwningLeaf(t *testing.T) {
	tests := []struct {
		name        string
		stationCode string
		s0          string
		want        config.NodeID
	}{
		{name: "strictly less than s0 goes to A", stationCode: "ASD", s0: "LEDN", want: config.LeafA},
		{name: "equal to s0 goes to B", stationCode: "LEDN", s0: "LEDN", want: config.LeafB},
		{name: "strictly greater than s0 goes to B", stationCode: "UT", s0: "LEDN", want: config.LeafB},
		{name: "byte order uppercase before lowercase", stationCode: "Z", s0: "a", want: config.LeafA},
		{name: "byte order prefix shorter than longer", stationCode: "AS", s0: "ASD", want: config.LeafA},
		{name: "empty string less than non-empty", stationCode: "", s0: "A", want: config.LeafA},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwningLeaf(tc.stationCode, tc.s0); got != tc.want {
				t.Errorf("OwningLeaf(%q, %q) = %q, want %q", tc.stationCode, tc.s0, got, tc.want)
			}
		})
	}
}

func TestSources(t *testing.T) {
	tests := []struct {
		id   config.NodeID
		want []config.NodeID
	}{
		{config.Central, []config.NodeID{config.LeafA, config.LeafB}},
		{config.LeafA, []config.NodeID{config.Central}},
		{config.LeafB, []config.NodeID{config.Central}},
	}

	for _, tc := range tests {
		got := Sources(tc.id)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Sources(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}

	t.Run("panics on unknown node", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic for unknown node, got nil")
			}
		}()
		_ = Sources(config.NodeID("invalid"))
	})
}

func TestSendMetaAndSendRows(t *testing.T) {
	t.Run("sendMeta posts to /internal/bootstrap/meta and trims trailing slash", func(t *testing.T) {
		var gotPath string
		var gotMeta Metadata
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&gotMeta); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		want := Metadata{S0: "LEDN", IDBase: 900, IsBootstrapped: true}
		if err := sendMeta(context.Background(), srv.Client(), srv.URL+"/", want); err != nil {
			t.Fatalf("sendMeta failed: %v", err)
		}
		if gotPath != "/internal/bootstrap/meta" {
			t.Errorf("path = %q, want /internal/bootstrap/meta", gotPath)
		}
		if gotMeta != want {
			t.Errorf("meta = %+v, want %+v", gotMeta, want)
		}
	})

	t.Run("sendRows preserves nullable and non-nullable timestamps", func(t *testing.T) {
		ts := time.Date(2025, 5, 1, 10, 30, 0, 0, time.UTC)
		wantRows := []ddbms.Row{
			{StopID: 1, RdtID: 100, ArrivalTime: &ts, DepartureTime: nil, StationCode: "ASD"},
			{StopID: 2, RdtID: 100, ArrivalTime: nil, DepartureTime: &ts, StationCode: "UT"},
		}

		var gotPath string
		var gotReq bootstrapRowsRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		if err := sendRows(context.Background(), srv.Client(), srv.URL, wantRows); err != nil {
			t.Fatalf("sendRows failed: %v", err)
		}
		if gotPath != "/internal/bootstrap/rows" {
			t.Errorf("path = %q, want /internal/bootstrap/rows", gotPath)
		}
		if !reflect.DeepEqual(gotReq.Rows, wantRows) {
			t.Errorf("rows = %+v, want %+v", gotReq.Rows, wantRows)
		}
	})

	t.Run("sendMeta propagates server error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "db error", http.StatusInternalServerError)
		}))
		defer srv.Close()

		err := sendMeta(context.Background(), srv.Client(), srv.URL, Metadata{S0: "LEDN", IDBase: 3})
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("err = %v, want error containing 500", err)
		}
	})
}

func TestHandleBootstrapRejectsLeafNode(t *testing.T) {
	for _, leaf := range []config.NodeID{config.LeafA, config.LeafB} {
		t.Run(string(leaf), func(t *testing.T) {
			cfg := &config.Config{Self: leaf}
			h := HandleBootstrap(cfg, nil)

			req := httptest.NewRequest(http.MethodPost, "/admin/bootstrap", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
			}
		})
	}
}

func TestBootstrapRejectsLeafNodeDirectly(t *testing.T) {
	cfg := &config.Config{Self: config.LeafA}
	_, err := Bootstrap(context.Background(), cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "central node") {
		t.Fatalf("err = %v, want central node error", err)
	}
}

func TestHandleBootstrapMetaValidation(t *testing.T) {
	cfg := &config.Config{Self: config.LeafA}
	h := HandleBootstrapMeta(cfg, nil)

	tests := []struct {
		name string
		body string
	}{
		{name: "malformed json", body: `{bad json`},
		{name: "empty s0", body: `{"s0":"","id_base":3,"is_bootstrapped":false}`},
		{name: "zero id_base", body: `{"s0":"LEDN","id_base":0,"is_bootstrapped":false}`},
		{name: "negative id_base", body: `{"s0":"LEDN","id_base":-3,"is_bootstrapped":false}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/internal/bootstrap/meta", bytes.NewBufferString(tc.body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
		})
	}
}

func TestHandleBootstrapRowsValidationAndEmptyBatch(t *testing.T) {
	h := HandleBootstrapRows(nil)

	t.Run("malformed json returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/internal/bootstrap/rows", bytes.NewBufferString(`not-json`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("empty batch returns 200 without touching db", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/internal/bootstrap/rows", bytes.NewBufferString(`{"rows":[]}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusOK, rec.Body.String())
		}
		var resp map[string]int
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if resp["inserted"] != 0 {
			t.Errorf("inserted = %d, want 0", resp["inserted"])
		}
	})
}
