package crud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/twopc"
	"transaction_management/internal/httpx"
)

// peerClient is the shared HTTP client used for inter-Node health
// checks and forwarded read requests, bounded by a 5-second timeout.
var peerClient = &http.Client{Timeout: 5 * time.Second}

// Node is what routing needs to know about Self.
type Node struct {
	Cfg   *config.Config
	Pool  *pgxpool.Pool
	Ready *atomic.Bool
}

// isUp reports whether a node can serve reads. Self is not probed over HTTP.
func (n Node) isUp(ctx context.Context) func(config.NodeID) bool {
	return func(id config.NodeID) bool {
		if id == n.Cfg.Self {
			return n.Ready.Load()
		}
		return ddbms.IsPeerHealthy(ctx, peerClient, n.Cfg.URLs[id])
	}
}

// getFromPeer sends a local-only read to a peer and decodes its answer into
// dst. It returns ErrNotFound if the peer doesn't have the row.
func (n Node) getFromPeer(ctx context.Context, peer config.NodeID, path string, dst any) error {
	status, err := httpx.GetJSON(ctx, peerClient, strings.TrimRight(n.Cfg.URLs[peer], "/")+path, dst)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	case status == http.StatusNotFound:
		return ErrNotFound
	case status != http.StatusOK:
		return fmt.Errorf("%w: peer %s returned status %d", ErrUnavailable, peer.Name(), status)
	}
	return nil
}

// RouteStopByID resolves a READ for a single stop by stop_id across the
// cluster. It checks the local database first, then asks the nodes that
// fragmentation.ReadTargets chooses.
func RouteStopByID(ctx context.Context, n Node, stopID int64) (StopResponse, error) {
	meta, err := fragmentation.RequireBootstrapped(ctx, n.Pool)
	if err != nil {
		return StopResponse{}, err
	}
	self := n.Cfg.Self

	if n.Ready.Load() {
		row, err := QueryStopByID(ctx, n.Pool, stopID)
		switch {
		case err == nil:
			return StopResponse{Data: row, ServedBy: self}, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return StopResponse{}, err
		case self.IsCentral():
			return StopResponse{}, ErrNotFound
		}
	}

	targets, complete, err := fragmentation.ReadTargets(nil, meta.S0, n.isUp(ctx))
	if err != nil {
		return StopResponse{}, err
	}
	for _, target := range targets {
		if target == self {
			continue
		}
		var row ddbms.Row
		err := n.getFromPeer(ctx, target, fmt.Sprintf("/internal/stops/%d", stopID), &row)
		switch {
		case err == nil:
			return StopResponse{Data: row, ServedBy: target}, nil
		case !errors.Is(err, ErrNotFound):
			complete = false
		}
	}
	if !complete {
		return StopResponse{}, ErrUnavailable
	}
	return StopResponse{}, ErrNotFound
}

// RouteStopsByStation resolves a READ for all stops of stationCode. C and the
// owning leaf answer locally; other nodes ask the node ReadTargets chooses.
func RouteStopsByStation(ctx context.Context, n Node, stationCode string) (StopsResponse, error) {
	meta, err := fragmentation.RequireBootstrapped(ctx, n.Pool)
	if err != nil {
		return StopsResponse{}, err
	}
	self := n.Cfg.Self

	owner := fragmentation.OwningLeaf(stationCode, meta.S0)
	if n.Ready.Load() && (self.IsCentral() || self == owner) {
		rows, err := QueryStopsByStation(ctx, n.Pool, stationCode)
		if err != nil {
			return StopsResponse{}, err
		}
		return StopsResponse{Data: rows, ServedBy: self}, nil
	}

	targets, _, err := fragmentation.ReadTargets(&stationCode, meta.S0, n.isUp(ctx))
	if err != nil {
		return StopsResponse{}, err
	}
	rows := make([]ddbms.Row, 0)
	path := "/internal/stops?station_code=" + url.QueryEscape(stationCode)
	if err := n.getFromPeer(ctx, targets[0], path, &rows); err != nil {
		return StopsResponse{}, err
	}
	return StopsResponse{Data: rows, ServedBy: targets[0]}, nil
}

// rowReader gives the 2PC coordinator the current value of a row, using the
// same routing as a user read.
type rowReader struct{ node Node }

// Get implements twopc.Reader.
func (rr rowReader) Get(ctx context.Context, stopID int64) (*ddbms.Row, error) {
	resp, err := RouteStopByID(ctx, rr.node, stopID)
	if err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

// NewCoordinator builds the 2PC coordinator the write routers use. local is
// this node's participant.
func NewCoordinator(n Node, local *twopc.Participant) *twopc.Coordinator {
	return &twopc.Coordinator{
		Cfg:   n.Cfg,
		Pool:  n.Pool,
		Local: local,
		Read:  rowReader{node: n},
	}
}

// rowFromInput builds the row a write asks for.
func rowFromInput(stopID int64, in StopInput) *ddbms.Row {
	return &ddbms.Row{
		StopID:        stopID,
		RdtID:         in.RdtID,
		ArrivalTime:   in.ArrivalTime,
		DepartureTime: in.DepartureTime,
		StationCode:   in.StationCode,
	}
}

// routeWrite runs op through 2PC. Every write goes this way, whichever node
// received it; the coordinator decides which nodes take part.
func routeWrite(ctx context.Context, coord *twopc.Coordinator, op fragmentation.Op, holdMS int) (WriteResponse, error) {
	if _, err := fragmentation.RequireBootstrapped(ctx, coord.Pool); err != nil {
		return WriteResponse{}, err
	}
	res, err := coord.Coordinate(ctx, op, holdMS)
	if err != nil {
		return WriteResponse{}, err
	}
	return WriteResponse{
		Data:         res.Row,
		GID:          res.GID,
		Participants: res.Participants,
		Down:         res.Down,
		Decision:     string(res.Decision),
	}, nil
}

// RouteCreateStop inserts a new stop. The coordinator assigns its stop_id.
func RouteCreateStop(ctx context.Context, coord *twopc.Coordinator, in StopInput) (WriteResponse, error) {
	op := fragmentation.Op{Kind: fragmentation.OpInsert, Row: rowFromInput(0, in)}
	return routeWrite(ctx, coord, op, in.HoldMS)
}

// RouteUpdateStop replaces the stop with stopID.
func RouteUpdateStop(ctx context.Context, coord *twopc.Coordinator, stopID int64, in StopInput) (WriteResponse, error) {
	op := fragmentation.Op{Kind: fragmentation.OpUpdate, StopID: stopID, Row: rowFromInput(stopID, in)}
	return routeWrite(ctx, coord, op, in.HoldMS)
}

// RouteDeleteStop deletes the stop with stopID.
func RouteDeleteStop(ctx context.Context, coord *twopc.Coordinator, stopID int64, holdMS int) (WriteResponse, error) {
	op := fragmentation.Op{Kind: fragmentation.OpDelete, StopID: stopID}
	return routeWrite(ctx, coord, op, holdMS)
}
