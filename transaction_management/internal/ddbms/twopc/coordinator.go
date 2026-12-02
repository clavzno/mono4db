package twopc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/fragmentation"
)

var (
	// client carries PREPARE, COMMIT and ABORT.
	client = &http.Client{Timeout: requestTimeout}
	// healthClient carries the health check before Phase 1.
	healthClient = &http.Client{Timeout: healthTimeout}
)

// Coordinator runs 2PC for the writes this node receives.
type Coordinator struct {
	Cfg   *config.Config
	Pool  *pgxpool.Pool
	Local *Participant
	Read  Reader
}

// Coordinate runs op atomically on every reachable participant. holdMS pauses
// between Phase 1 and the decision, for demos and tests.
//
// It returns an error wrapping ErrNotReady, ErrAborted or ErrUnavailable on
// failure. On success the decision is logged; Phase 2 finishes in the
// background.
func (c *Coordinator) Coordinate(ctx context.Context, op fragmentation.Op, holdMS int) (Result, error) {
	if !c.Local.Ready.Load() {
		return Result{}, ErrNotReady
	}
	meta, err := fragmentation.RequireBootstrapped(ctx, c.Pool)
	if err != nil {
		return Result{}, err
	}

	op, old, err := c.complete(ctx, op)
	if err != nil {
		return Result{}, err
	}
	parts, err := fragmentation.Participants(op, old, meta.S0)
	if err != nil {
		return Result{}, err
	}

	active, down := c.split(ctx, parts)
	if err := checkAvailable(op, parts, down); err != nil {
		return Result{}, err
	}

	// OLD: before the batch write, Coordinate allocated the transaction ID here.
	// var n int64
	// if err := c.Pool.QueryRow(ctx, queryNextGID).Scan(&n); err != nil {
	//     return Result{}, fmt.Errorf("next gid: %w", err)
	// }
	// res := Result{GID: fmt.Sprintf("%s-%d", c.Cfg.Self, n), Row: op.Row, Participants: active}

	// The shared coordinator now allocates the transaction ID for both kinds of write.
	res := Result{Row: op.Row, Participants: active}
	for _, id := range config.AllNodes {
		if _, ok := down[id]; ok {
			res.Down = append(res.Down, id)
		}
	}
	// Build the single-stop requests here so the shared coordinator can also accept batches.
	requests := make(map[config.NodeID]PrepareRequest, len(active))
	for _, id := range active {
		requests[id] = PrepareRequest{Op: parts[id], Down: down}
	}
	return c.coordinate(ctx, res, requests, holdMS)
}

// for MakeRoute page
// coordinate logs one decision for the prepared operations on each participant.
func (c *Coordinator) coordinate(ctx context.Context, res Result, requests map[config.NodeID]PrepareRequest, holdMS int) (Result, error) {
	active := res.Participants
	var n int64
	if err := c.Pool.QueryRow(ctx, queryNextGID).Scan(&n); err != nil {
		return Result{}, fmt.Errorf("next gid: %w", err)
	}
	res.GID = fmt.Sprintf("%s-%d", c.Cfg.Self, n)

	if err := c.logStarted(ctx, res.GID, active); err != nil {
		return Result{}, fmt.Errorf("log %s: %w", res.GID, err)
	}

	ctx = context.WithoutCancel(ctx)

	for _, id := range active {
		// OLD: request was built here from one stop operation
		// req := PrepareRequest{GID: res.GID, Op: parts[id], Down: down}

		// Use the caller's request bc we have batches now, which can contain one stop or a route batch
		req := requests[id]
		req.GID = res.GID
		if err := c.prepare(ctx, id, req); err != nil {
			c.abort(res.GID, active)
			return Result{}, fmt.Errorf("%w: %s: %s voted NO: %v", ErrAborted, res.GID, id.Name(), err)
		}
	}

	time.Sleep(time.Duration(holdMS) * time.Millisecond)

	if err := c.SetState(res.GID, StateCommit); err != nil {
		go c.settle(res.GID, active)
		return Result{}, fmt.Errorf("log decision for %s (outcome unknown): %w", res.GID, err)
	}
	res.Decision = DecisionCommit
	// OLD: every commit was sent in the background
	// go c.FinishAll(res.GID, active, DecisionCommit)

	// Try central first for a route batch so an immediate refresh can see the new route.
	// FinishAll still delivers or retries the decision for every participant.
	if len(requests[config.Central].Ops) > 0 {
		c.sendDecision(config.Central, res.GID, DecisionCommit)
	}
	go c.FinishAll(res.GID, active, DecisionCommit)
	return res, nil
}

// complete fills in what op still lacks: the new stop_id for an insert, or the
// current row for an update or delete. It does not modify the caller's row.
func (c *Coordinator) complete(ctx context.Context, op fragmentation.Op) (fragmentation.Op, *ddbms.Row, error) {
	if op.Kind == fragmentation.OpInsert {
		if op.Row == nil {
			return op, nil, errors.New("insert has no row")
		}
		if err := c.Pool.QueryRow(ctx, queryNextStopID).Scan(&op.StopID); err != nil {
			return op, nil, fmt.Errorf("next stop_id: %w", err)
		}
		row := *op.Row
		row.StopID = op.StopID
		op.Row = &row
		return op, nil, nil
	}

	old, err := c.Read.Get(ctx, op.StopID)
	if err != nil {
		return op, nil, fmt.Errorf("read stop %d: %w", op.StopID, err)
	}
	return op, old, nil
}

// split health-checks the participants and divides them into the active ones,
// in the order C, A, B, and the down ones with the operation each misses.
func (c *Coordinator) split(
	ctx context.Context,
	parts map[config.NodeID]fragmentation.Op,
) (active []config.NodeID, down map[config.NodeID]fragmentation.Op) {
	down = map[config.NodeID]fragmentation.Op{}
	for _, id := range config.AllNodes {
		op, ok := parts[id]
		if !ok {
			continue
		}
		// OLD: the health check used to be written inline
		// if id == c.Cfg.Self || ddbms.IsPeerHealthy(ctx, healthClient, c.Cfg.URLs[id]) {

		// share the same check with MakeRoute
		if c.isParticipantUp(ctx, id) {
			active = append(active, id)
		} else {
			down[id] = op
		}
	}
	return active, down
}
// for MakeRoute
// isParticipantUp skips the HTTP health check for the local node.
// The caller checks local readiness separately. Remote nodes must return HTTP 200
func (c *Coordinator) isParticipantUp(ctx context.Context, id config.NodeID) bool {
	return id == c.Cfg.Self || ddbms.IsPeerHealthy(ctx, healthClient, c.Cfg.URLs[id])
}

// checkAvailable rejects writes that can't be run safely with these nodes down.
// While C is up it holds every row and logs for the leaves, so anything goes.
func checkAvailable(op fragmentation.Op, parts, down map[config.NodeID]fragmentation.Op) error {
	if _, centralDown := down[config.Central]; !centralDown {
		return nil
	}
	if len(down) > 1 {
		return fmt.Errorf("%w: C and the owning leaf are both down", ErrUnavailable)
	}
	// An update with two leaves in P(q) moves the row between them.
	if op.Kind == fragmentation.OpUpdate && len(parts) == 3 {
		return fmt.Errorf("%w: a row can't move between leaves while C is down", ErrUnavailable)
	}
	return nil
}

// prepare asks one participant to vote. A nil error is YES.
func (c *Coordinator) prepare(ctx context.Context, id config.NodeID, req PrepareRequest) error {
	if id == c.Cfg.Self {
		if err := c.Local.Prepare(ctx, req); err != nil {
			return errors.New(concurrency.Reason(err))
		}
		return nil
	}

	resp, err := c.post(ctx, id, "prepare", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var vote Vote
	if err := json.NewDecoder(resp.Body).Decode(&vote); err != nil || vote.Reason == "" {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return errors.New(vote.Reason)
}

// post sends a 2PC request to a peer.
func (c *Coordinator) post(ctx context.Context, id config.NodeID, action string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(c.Cfg.URLs[id], "/") + "/internal/2pc/" + action
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return client.Do(req)
}

// abort takes the abort path. It tries every participant once before
// returning, so the user normally sees the locks already released, and leaves
// any retries to the background.
func (c *Coordinator) abort(gid string, active []config.NodeID) {
	if err := c.SetState(gid, StateAbort); err != nil {
		log.Printf("2pc %s: log abort: %v", gid, err)
	}
	acked := true
	for _, id := range active {
		acked = c.sendDecision(id, gid, DecisionAbort) && acked
	}
	if !acked {
		go c.FinishAll(gid, active, DecisionAbort)
		return
	}
	if err := c.SetState(gid, StateDone); err != nil {
		log.Printf("2pc %s: log done: %v", gid, err)
	}
}

// settle finishes a transaction whose commit record may or may not have been
// written, once the log can be read again.
func (c *Coordinator) settle(gid string, active []config.NodeID) {
	for {
		time.Sleep(retryInterval)
		ctx, cancel := context.WithTimeout(context.Background(), logTimeout)
		var state State
		err := c.Pool.QueryRow(ctx, queryLogRead, gid).Scan(&state)
		cancel()
		switch {
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			continue
		case state == StateCommit:
			c.FinishAll(gid, active, DecisionCommit)
		default:
			c.abort(gid, active)
		}
		return
	}
}

// FinishAll sends the decision to every node in active, retrying each until it
// acknowledges, then logs done. It blocks until then. Recovery uses it too.
func (c *Coordinator) FinishAll(gid string, active []config.NodeID, d Decision) {
	var wg sync.WaitGroup
	for _, id := range active {
		wg.Go(func() {
			for !c.sendDecision(id, gid, d) {
				time.Sleep(retryInterval)
			}
		})
	}
	wg.Wait()
	if err := c.SetState(gid, StateDone); err != nil {
		log.Printf("2pc %s: log done: %v", gid, err)
	}
}

// sendDecision delivers the decision once and reports whether it was
// acknowledged. It never uses a user request's context.
func (c *Coordinator) sendDecision(id config.NodeID, gid string, d Decision) bool {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	if id == c.Cfg.Self {
		finish := concurrency.CommitPrepared
		if d == DecisionAbort {
			finish = concurrency.RollbackPrepared
		}
		return finish(ctx, c.Pool, gid) == nil
	}

	resp, err := c.post(ctx, id, string(d), FinishRequest{GID: gid})
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// logStarted records gid and its active participants before any PREPARE.
func (c *Coordinator) logStarted(ctx context.Context, gid string, active []config.NodeID) error {
	ids := make([]string, len(active))
	for i, id := range active {
		ids[i] = string(id)
	}
	_, err := c.Pool.Exec(ctx, queryLogStarted, gid, ids)
	return err
}

// SetState moves gid to a new state in the coordinator log, committing at once.
func (c *Coordinator) SetState(gid string, s State) error {
	ctx, cancel := context.WithTimeout(context.Background(), logTimeout)
	defer cancel()
	_, err := c.Pool.Exec(ctx, queryLogState, gid, string(s))
	return err
}
