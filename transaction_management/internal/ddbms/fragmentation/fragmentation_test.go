package fragmentation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestParticipants(t *testing.T) {
	const s0 = "M"
	row := func(id int64, code string) *ddbms.Row {
		return &ddbms.Row{StopID: id, RdtID: 1, StationCode: code}
	}
	newA, newB, newS0 := row(7, "C"), row(7, "T"), row(7, s0)
	oldA, oldB, oldS0 := row(7, "A"), row(7, "Z"), row(7, s0)

	insert := func(r *ddbms.Row) Op { return Op{Kind: OpInsert, StopID: 7, Row: r} }
	update := func(r *ddbms.Row) Op { return Op{Kind: OpUpdate, StopID: 7, Row: r} }
	del := Op{Kind: OpDelete, StopID: 7}
	// same is the expected result when C and one leaf both run op unchanged.
	same := func(leaf config.NodeID, op Op) map[config.NodeID]Op {
		return map[config.NodeID]Op{config.Central: op, leaf: op}
	}
	move := func(from, to config.NodeID, op Op) map[config.NodeID]Op {
		return map[config.NodeID]Op{
			config.Central: op,
			from:           {Kind: OpDelete, StopID: 7},
			to:             {Kind: OpInsert, StopID: 7, Row: op.Row},
		}
	}

	tests := []struct {
		name string
		op   Op
		old  *ddbms.Row
		want map[config.NodeID]Op
	}{
		{"insert on A", insert(newA), nil, same(config.LeafA, insert(newA))},
		{"insert on B", insert(newB), nil, same(config.LeafB, insert(newB))},
		{"insert at s0 goes to B", insert(newS0), nil, same(config.LeafB, insert(newS0))},
		{"delete on A", del, oldA, same(config.LeafA, del)},
		{"delete on B", del, oldB, same(config.LeafB, del)},
		{"delete at s0 goes to B", del, oldS0, same(config.LeafB, del)},
		{"update within A", update(newA), oldA, same(config.LeafA, update(newA))},
		{"update within B", update(newB), oldB, same(config.LeafB, update(newB))},
		{"update from s0 stays on B", update(newB), oldS0, same(config.LeafB, update(newB))},
		{"move A to B", update(newB), oldA, move(config.LeafA, config.LeafB, update(newB))},
		{"move B to A", update(newA), oldB, move(config.LeafB, config.LeafA, update(newA))},
		{"move A to exactly s0", update(newS0), oldA, move(config.LeafA, config.LeafB, update(newS0))},
		{"move s0 to A", update(newA), oldS0, move(config.LeafB, config.LeafA, update(newA))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Participants(tc.op, tc.old, s0)
			if err != nil {
				t.Fatalf("Participants: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("participants = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParticipantsValidation(t *testing.T) {
	row := &ddbms.Row{StopID: 7, StationCode: "A"}
	other := &ddbms.Row{StopID: 8, StationCode: "A"}

	tests := []struct {
		name    string
		op      Op
		old     *ddbms.Row
		wantErr string
	}{
		{"empty kind", Op{StopID: 7, Row: row}, row, "unknown operation"},
		{"unknown kind", Op{Kind: "upsert", StopID: 7, Row: row}, row, "unknown operation"},
		{"kind is case sensitive", Op{Kind: "INSERT", StopID: 7, Row: row}, nil, "unknown operation"},
		{"insert without row", Op{Kind: OpInsert, StopID: 7}, nil, "has no row"},
		{"update without row", Op{Kind: OpUpdate, StopID: 7}, row, "has no row"},
		{"insert row id mismatch", Op{Kind: OpInsert, StopID: 7, Row: other}, nil, "row has stop_id 8"},
		{"update row id mismatch", Op{Kind: OpUpdate, StopID: 7, Row: other}, row, "row has stop_id 8"},
		{"update without current row", Op{Kind: OpUpdate, StopID: 7, Row: row}, nil, "needs the current row"},
		{"delete without current row", Op{Kind: OpDelete, StopID: 7}, nil, "needs the current row"},
		{"update current row id mismatch", Op{Kind: OpUpdate, StopID: 7, Row: row}, other, "current row has stop_id 8"},
		{"delete current row id mismatch", Op{Kind: OpDelete, StopID: 7}, other, "current row has stop_id 8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Participants(tc.op, tc.old, "M")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
			if got != nil {
				t.Errorf("participants = %+v, want nil", got)
			}
		})
	}
}

func TestOpJSONRoundTrip(t *testing.T) {
	ts := time.Date(2025, 5, 1, 10, 30, 0, 0, time.UTC)
	for _, op := range []Op{
		{Kind: OpInsert, StopID: 7, Row: &ddbms.Row{StopID: 7, ArrivalTime: &ts, StationCode: "A"}},
		{Kind: OpDelete, StopID: 7},
	} {
		data, err := json.Marshal(op)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if hasRow := strings.Contains(string(data), `"row"`); hasRow != (op.Row != nil) {
			t.Errorf("%s encodes as %s", op.Kind, data)
		}
		var got Op
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !reflect.DeepEqual(got, op) {
			t.Errorf("round trip = %+v, want %+v", got, op)
		}
	}
}

func TestReadTargets(t *testing.T) {
	const c, a, b = config.Central, config.LeafA, config.LeafB
	codeA, codeS0, codeB := "A", "M", "Z"
	stations := []struct {
		name  string
		code  *string
		needs []config.NodeID
	}{
		{"by stop_id", nil, []config.NodeID{a, b}},
		{"station on A", &codeA, []config.NodeID{a}},
		{"station at s0", &codeS0, []config.NodeID{b}},
		{"station on B", &codeB, []config.NodeID{b}},
	}

	for _, st := range stations {
		for mask := 0; mask < 8; mask++ {
			up := map[config.NodeID]bool{c: mask&1 != 0, a: mask&2 != 0, b: mask&4 != 0}
			name := fmt.Sprintf("%s/C=%t,A=%t,B=%t", st.name, up[c], up[a], up[b])
			t.Run(name, func(t *testing.T) {
				var probed []config.NodeID
				targets, complete, err := ReadTargets(st.code, "M", func(id config.NodeID) bool {
					probed = append(probed, id)
					return up[id]
				})

				var want []config.NodeID
				wantComplete := false
				wantProbed := []config.NodeID{c}
				if up[c] {
					want, wantComplete = []config.NodeID{c}, true
				} else {
					wantProbed = append(wantProbed, st.needs...)
					for _, leaf := range st.needs {
						if up[leaf] {
							want = append(want, leaf)
						}
					}
					wantComplete = len(want) == len(st.needs)
				}

				if want == nil {
					if !errors.Is(err, ErrUnavailable) {
						t.Errorf("err = %v, want ErrUnavailable", err)
					}
				} else if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
				if !reflect.DeepEqual(targets, want) {
					t.Errorf("targets = %v, want %v", targets, want)
				}
				if complete != wantComplete {
					t.Errorf("complete = %t, want %t", complete, wantComplete)
				}
				if !reflect.DeepEqual(probed, wantProbed) {
					t.Errorf("probed = %v, want %v", probed, wantProbed)
				}
			})
		}
	}
}

// byteOrderCases are pairs where byte order differs from, or is easy to confuse
// with, a locale's collation.
var byteOrderCases = []struct {
	code, s0 string
	want     config.NodeID
}{
	{"a", "Z", config.LeafB},
	{"B", "a", config.LeafA},
	{"asd", "ASD", config.LeafB},
	{"É", "Z", config.LeafB},
	{"Z", "É", config.LeafA},
	{"A_B", "AAB", config.LeafB},
	{"A-C", "AB", config.LeafA},
	{"A B", "AA", config.LeafA},
	{"10", "9", config.LeafA},
	{"ASD ", "ASD", config.LeafB},
	{"", "", config.LeafB},
}

func TestOwningLeafByteOrder(t *testing.T) {
	for _, tc := range byteOrderCases {
		if got := OwningLeaf(tc.code, tc.s0); got != tc.want {
			t.Errorf("OwningLeaf(%q, %q) = %q, want %q", tc.code, tc.s0, got, tc.want)
		}
	}
}

func TestHelpersPanicOnInvalidNode(t *testing.T) {
	for _, id := range []config.NodeID{"", "C", "SITE1", "site4"} {
		for name, call := range map[string]func(){
			"NodeInsertOffset": func() { NodeInsertOffset(id) },
			"Sources":          func() { Sources(id) },
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("%s(%q) did not panic", name, id)
					}
				}()
				call()
			}()
		}
	}
}

func TestHandleBootstrapMetaRejectsIncompleteBodies(t *testing.T) {
	h := HandleBootstrapMeta(&config.Config{Self: config.LeafA}, nil)
	for _, body := range []string{``, `null`, `{}`, `[]`, `{"s0":"M"}`, `{"id_base":3}`, `{"s0":"M","id_base":"3"}`} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/bootstrap/meta", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400", body, rec.Code)
		}
	}
}
