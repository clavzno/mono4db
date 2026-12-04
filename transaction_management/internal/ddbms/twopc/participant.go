package twopc

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/replication"
	"transaction_management/internal/httpx"
)

// Participant is this node's side of 2PC.
type Participant struct {
	Self  config.NodeID
	Pool  *pgxpool.Pool
	Ready *atomic.Bool
}

// Register adds the participant endpoints to mux.
func (p *Participant) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /internal/2pc/prepare", p.handlePrepare)
	mux.HandleFunc("POST /internal/2pc/commit", p.handleFinish(concurrency.CommitPrepared))
	mux.HandleFunc("POST /internal/2pc/abort", p.handleFinish(concurrency.RollbackPrepared))
}

// OLD: Prepare applies req.Op and leaves it prepared under req.GID. A nil error is a
// YES vote. The coordinator calls this directly when it is a participant.
//
// Prepare handles a single stop or a route batch under req.GID.
// A nil error is a YES vote. The coordinator calls this directly when it is a participant.
func (p *Participant) Prepare(ctx context.Context, req PrepareRequest) error {
	prepared, err := concurrency.IsPrepared(ctx, p.Pool, req.GID)
	if err != nil || prepared {
		return err // a repeated PREPARE votes YES again
	}
	if !p.Ready.Load() {
		return ErrNotReady
	}

	tx, err := concurrency.Begin(ctx, p.Pool)
	if err != nil {
		return err
	}
	// Roll back if either write path returns before preparing the transaction
	defer tx.Rollback()

	// For MakeRoute, prepare all this node's stops in the same transaction.
	if len(req.Ops) > 0 {
		return prepareRouteStops(ctx, tx, req)
	}

	image, err := tx.Apply(ctx, req.Op)
	if err == nil {
		err = replication.LogForDown(ctx, tx, p.Self, req.GID, req.Down, image)
	}
	if err != nil {
		// OLD: tx.Rollback() was here
		// The deferred rollback also covers errors in the batch path above
		return err
	}
	return tx.Prepare(ctx, req.GID)
}

// handlePrepare serves POST /internal/2pc/prepare.
func (p *Participant) handlePrepare(w http.ResponseWriter, r *http.Request) {
	var req PrepareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := p.Prepare(r.Context(), req); err != nil {
		httpx.WriteJSON(w, http.StatusConflict, Vote{Vote: VoteNo, Reason: concurrency.Reason(err)})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, Vote{Vote: VoteYes})
}

// handleFinish serves commit and abort; finish decides which. It answers even
// while the node is catching up, so that decisions are never held back.
func (p *Participant) handleFinish(
	finish func(context.Context, *pgxpool.Pool, string) error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req FinishRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := finish(r.Context(), p.Pool, req.GID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"ack": "ACK"})
	}
}
