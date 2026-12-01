package twopc

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/testutil"
)

// send posts body to node id's 2PC endpoint and returns status and body.
func (c *cluster) send(id config.NodeID, action string, body any) (int, string) {
	c.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(testCtx(c.t), http.MethodPost,
		c.urls[id]+"/internal/2pc/"+action, strings.NewReader(string(b)))
	if err != nil {
		c.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s on %s: %v", action, id, err)
	}
	defer resp.Body.Close()
	var raw json.RawMessage
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusConflict {
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			c.t.Fatalf("decode %s response: %v", action, err)
		}
	}
	return resp.StatusCode, string(raw)
}

func (c *cluster) wantVote(id config.NodeID, req PrepareRequest, reason string) {
	c.t.Helper()
	status, body := c.send(id, "prepare", req)
	wantStatus, want := http.StatusOK, Vote{Vote: VoteYes}
	if reason != "" {
		wantStatus, want = http.StatusConflict, Vote{Vote: VoteNo, Reason: reason}
	}
	got := decodeInto[Vote](c.t, []byte(body))
	if reason != "" && strings.Contains(got.Reason, reason) {
		got.Reason = reason
	}
	if status != wantStatus || got != want {
		c.t.Errorf("prepare %s on %s = %d %s, want %d %+v", req.GID, id.Name(), status, body, wantStatus, want)
	}
}

func (c *cluster) wantAck(id config.NodeID, action, gid string) {
	c.t.Helper()
	status, body := c.send(id, action, FinishRequest{GID: gid})
	if status != http.StatusOK {
		c.t.Errorf("%s %s on %s: status = %d %s, want 200", action, gid, id.Name(), status, body)
	}
}

func TestParticipantVotesYes(t *testing.T) {
	c := newCluster(t)
	gid := testutil.GID("site2")
	req := PrepareRequest{GID: gid, Op: updateOp(1, "BBB")}

	c.wantVote(nC, req, "")
	if got := c.prepared(nC); !slices.Equal(got, []string{gid}) {
		t.Fatalf("prepared = %v, want [%s]", got, gid)
	}
	c.wantRows(nC, seedA, seedB) // no dirty reads

	t.Run("repeated PREPARE votes YES again", func(t *testing.T) {
		c.wantVote(nC, req, "")
		if got := c.prepared(nC); len(got) != 1 {
			t.Errorf("prepared = %v, want one", got)
		}
	})
	t.Run("repeated PREPARE while not ready votes YES", func(t *testing.T) {
		c.nodes[nC].ready.Store(false)
		defer c.nodes[nC].ready.Store(true)
		c.wantVote(nC, req, "")
	})
	t.Run("commit is idempotent and applies once", func(t *testing.T) {
		c.wantAck(nC, "commit", gid)
		c.wantAck(nC, "commit", gid)
		c.wantRows(nC, "1|99|-|-|BBB", seedB)
		if got := c.prepared(nC); len(got) != 0 {
			t.Errorf("prepared = %v, want none", got)
		}
	})
}

func TestParticipantVotesNo(t *testing.T) {
	c := newCluster(t)
	missing := fragmentation.Op{Kind: fragmentation.OpUpdate, StopID: 404, Row: row(404, 1, "AAA")}
	duplicate := fragmentation.Op{Kind: fragmentation.OpInsert, StopID: 1, Row: row(1, 1, "AAA")}
	down := map[config.NodeID]fragmentation.Op{nA: deleteOp(1)}

	tests := []struct {
		name     string
		gid      string
		op       fragmentation.Op
		notReady bool
		reason   string // must be contained in the vote's reason
	}{
		{"not ready", testutil.GID("site1"), deleteOp(1), true, ErrNotReady.Error()},
		{"update of missing row", testutil.GID("site1"), missing, false, "missing row"},
		{"delete of missing row", testutil.GID("site1"), deleteOp(404), false, "missing row"},
		{"duplicate key", testutil.GID("site1"), duplicate, false, "duplicate key"},
		{"insert without row", testutil.GID("site1"), fragmentation.Op{Kind: fragmentation.OpInsert, StopID: 5}, false, "no row"},
		{"unknown operation", testutil.GID("site1"), fragmentation.Op{Kind: "upsert", StopID: 1}, false, "unknown operation"},
		{"unsafe gid", "x'; DROP TABLE stop; --", deleteOp(1), false, "invalid gid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c.nodes[nC].ready.Store(!tc.notReady)
			defer c.nodes[nC].ready.Store(true)
			c.wantVote(nC, PrepareRequest{GID: tc.gid, Op: tc.op, Down: down}, tc.reason)
			if got := c.prepared(nC); len(got) != 0 {
				t.Errorf("prepared after NO = %v", got)
			}
			c.wantRows(nC, seedA, seedB)
			if got := c.repl(nC); len(got) != 0 {
				t.Errorf("replication log after NO = %v", got)
			}
			if n := c.nodes[nC].pool.Stat().AcquiredConns(); n != 0 {
				t.Errorf("connections still acquired = %d", n)
			}
		})
	}

	t.Run("lock timeout", func(t *testing.T) {
		holder := testutil.GID("site1")
		c.wantVote(nC, PrepareRequest{GID: holder, Op: updateOp(1, "BBB")}, "")
		start := time.Now()
		c.wantVote(nC, PrepareRequest{GID: testutil.GID("site1"), Op: deleteOp(1)}, "lock timeout")
		if d := time.Since(start); d >= requestTimeout {
			t.Errorf("NO took %v, must come before the coordinator's timeout %v", d, requestTimeout)
		}
		if got := c.prepared(nC); !slices.Equal(got, []string{holder}) {
			t.Errorf("prepared = %v, want only the holder %s", got, holder)
		}
		c.wantAck(nC, "abort", holder)
	})
}

func TestParticipantAbort(t *testing.T) {
	c := newCluster(t)
	gid := testutil.GID("site3")
	down := map[config.NodeID]fragmentation.Op{nA: deleteOp(1)}
	c.wantVote(nC, PrepareRequest{GID: gid, Op: deleteOp(1), Down: down}, "")

	c.wantAck(nC, "abort", gid)
	c.wantAck(nC, "abort", gid)
	c.wantRows(nC, seedA, seedB)
	if got := c.repl(nC); len(got) != 0 {
		t.Errorf("replication log after abort = %v", got)
	}
	if got := c.prepared(nC); len(got) != 0 {
		t.Errorf("prepared = %v, want none", got)
	}
}

func TestParticipantFinishUnknownAndNotReady(t *testing.T) {
	c := newCluster(t)
	c.nodes[nC].ready.Store(false)

	for _, action := range []string{"commit", "abort"} {
		t.Run(action+" of unknown gid is ACKed", func(t *testing.T) {
			status, body := c.send(nC, action, FinishRequest{GID: testutil.GID("site1")})
			if status != http.StatusOK || body != `{"ack":"ACK"}` {
				t.Errorf("= %d %s, want 200 ACK", status, body)
			}
		})
		t.Run(action+" resolves while not ready", func(t *testing.T) {
			gid := testutil.GID("site1")
			c.nodes[nC].ready.Store(true)
			c.wantVote(nC, PrepareRequest{GID: gid, Op: updateOp(2, "YYY")}, "")
			c.nodes[nC].ready.Store(false)
			c.wantAck(nC, action, gid)
			if got := c.prepared(nC); len(got) != 0 {
				t.Errorf("prepared = %v, want none", got)
			}
		})
		t.Run(action+" of invalid gid is not ACKed", func(t *testing.T) {
			status, _ := c.send(nC, action, FinishRequest{GID: "nonsense"})
			if status != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", status)
			}
		})
	}
	c.wantRows(nC, seedA, "2|99|-|-|YYY") // from the commit case
}

func TestParticipantPrepareDirect(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := c.nodes[nC].part.Prepare(ctx, PrepareRequest{GID: testutil.GID("site1"), Op: deleteOp(1)})
	if err == nil {
		t.Error("Prepare with a cancelled context succeeded")
	}
	if got := c.prepared(nC); len(got) != 0 {
		t.Errorf("prepared = %v, want none", got)
	}
}
