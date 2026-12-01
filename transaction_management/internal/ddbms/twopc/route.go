package twopc

import (
	"context"
	"errors"
	"fmt"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/fragmentation"
)

// for MakeRoute page
// CoordinateRoute reserves one route ID on central and prepares each node's
// stops under the same transaction decision.
func (c *Coordinator) CoordinateRoute(ctx context.Context, codes []string) (int64, error) {
	if len(codes) < 2 {
		return 0, errors.New("a route needs at least two stops")
	}
	if !c.Cfg.Self.IsCentral() {
		return 0, ErrUnavailable
	}
	if !c.Local.Ready.Load() {
		return 0, ErrNotReady
	}
	meta, err := fragmentation.RequireBootstrapped(ctx, c.Pool)
	if err != nil {
		return 0, err
	}

	// If a leaf that owns any stop is unavailable, 
	// MakeRoute returns HTTP 503 before preparing the batch.
	needed := map[config.NodeID]bool{config.Central: true}
	for _, code := range codes {
		needed[fragmentation.OwningLeaf(code, meta.S0)] = true
	}
	var active []config.NodeID
	for _, id := range config.AllNodes {
		if !needed[id] {
			continue
		}
		if !c.isParticipantUp(ctx, id) {
			return 0, fmt.Errorf("%w: %s is not ready to create the route", ErrUnavailable, id.Name())
		}
		active = append(active, id)
	}

	var routeID int64
	if err := c.Pool.QueryRow(ctx, queryReserveRouteID).Scan(&routeID); err != nil {
		return 0, fmt.Errorf("reserve route ID: %w", err)
	}

	requests := make(map[config.NodeID]PrepareRequest, len(active))
	for _, code := range codes {
		op, _, err := c.complete(ctx, fragmentation.Op{
			Kind: fragmentation.OpInsert,
			Row:  &ddbms.Row{RdtID: routeID, StationCode: code},
		})
		if err != nil {
			return 0, err
		}
		for _, id := range []config.NodeID{config.Central, fragmentation.OwningLeaf(code, meta.S0)} {
			req := requests[id]
			req.Ops = append(req.Ops, op)
			requests[id] = req
		}
	}

	_, err = c.coordinate(ctx, Result{Participants: active}, requests, 0)
	return routeID, err
}

// for MakeRoute page
// queryReserveRouteID atomically advances the central counter past existing routes.
const queryReserveRouteID = `
	INSERT INTO ddbms_meta (key, value)
	VALUES ('last_rdt_id', (SELECT (COALESCE(MAX(rdt_id), 0) + 1)::text FROM stop))
	ON CONFLICT (key) DO UPDATE
	SET value = GREATEST(ddbms_meta.value::bigint + 1, EXCLUDED.value::bigint)::text
	RETURNING value::bigint
`

// for MakeRoute page
// Each node prepares all of its stops in the same local transaction.
func prepareRouteStops(ctx context.Context, tx *concurrency.LocalTx, req PrepareRequest) error {
	if len(req.Down) != 0 {
		return errors.New("route batches require every owning node")
	}
	for _, op := range req.Ops {
		if op.Kind != fragmentation.OpInsert {
			return errors.New("route batches only support inserts")
		}
		if _, err := tx.Apply(ctx, op); err != nil {
			return err
		}
	}
	return tx.Prepare(ctx, req.GID)
}
