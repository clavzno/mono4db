package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	payload := map[string]any{"status": "ok", "count": 3}

	WriteJSON(rec, http.StatusCreated, payload)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if got["status"] != "ok" || got["count"] != float64(3) {
		t.Fatalf("body = %v, want %v", got, payload)
	}
}

func TestPostJSON(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		type reqBody struct {
			S0     string `json:"s0"`
			IDBase int64  `json:"id_base"`
		}

		var gotMethod, gotCT string
		var gotBody reqBody
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotCT = r.Header.Get("Content-Type")
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		want := reqBody{S0: "LEDN", IDBase: 1200}
		if err := PostJSON(context.Background(), srv.Client(), srv.URL, want); err != nil {
			t.Fatalf("PostJSON returned unexpected error: %v", err)
		}
		if gotMethod != http.MethodPost {
			t.Errorf("method = %q, want POST", gotMethod)
		}
		if gotCT != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", gotCT)
		}
		if gotBody != want {
			t.Errorf("decoded body = %+v, want %+v", gotBody, want)
		}
	})

	t.Run("non-200 status includes response body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "node unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		err := PostJSON(context.Background(), srv.Client(), srv.URL, map[string]string{"k": "v"})
		if err == nil {
			t.Fatal("expected error for 503 response, got nil")
		}
		if !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "node unavailable") {
			t.Errorf("error = %q, want status 503 and body snippet", err.Error())
		}
	})

	t.Run("marshal error", func(t *testing.T) {
		err := PostJSON(context.Background(), http.DefaultClient, "http://127.0.0.1:0", make(chan int))
		if err == nil || !strings.Contains(err.Error(), "marshal") {
			t.Fatalf("error = %v, want marshal error", err)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := PostJSON(ctx, srv.Client(), srv.URL, map[string]string{"a": "b"})
		if err == nil {
			t.Fatal("expected error for canceled context, got nil")
		}
	})
}
