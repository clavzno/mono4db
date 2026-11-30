package crud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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

// fetchFromPeer forwards a local-only READ request to a peer Node and
// decodes its JSON response into dst. It prefers the central Node C
// when C is healthy and falls back to fallback otherwise. It returns
// the NodeID that served the request, or ErrNotFound / ErrUnavailable
// on failure.
func fetchFromPeer(ctx context.Context, cfg *config.Config, fallback config.NodeID, path string, dst any) (config.NodeID, error) {
	target := config.Central
	if !ddbms.IsPeerHealthy(ctx, peerClient, cfg.URLs[config.Central]) {
		target = fallback
	}

	endpoint := strings.TrimRight(cfg.URLs[target], "/") + path
	status, err := httpx.GetJSON(ctx, peerClient, endpoint, dst)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if status == http.StatusNotFound {
		return "", ErrNotFound
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("%w: peer %s returned status %d", ErrUnavailable, target, status)
	}
	return target, nil
}

// RouteStopByID resolves a READ for a single stop by stop_id across
// the cluster. It checks the local database first; if this Node is a
// leaf and does not hold the row, it forwards to C if C is healthy,
// or otherwise to the sibling leaf.
func RouteStopByID(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, stopID int64) (StopResponse, error) {
	if _, err := fragmentation.RequireBootstrapped(ctx, pool); err != nil {
		return StopResponse{}, err
	}

	if row, err := QueryStopByID(ctx, pool, stopID); err == nil {
		return StopResponse{Data: row, ServedBy: cfg.Self}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return StopResponse{}, err
	} else if cfg.Self.IsCentral() {
		return StopResponse{}, ErrNotFound
	}

	var row ddbms.Row
	path := fmt.Sprintf("/internal/stops/%d", stopID)
	target, err := fetchFromPeer(ctx, cfg, cfg.Self.OtherLeaf(), path, &row)
	if err != nil {
		return StopResponse{}, err
	}
	return StopResponse{Data: row, ServedBy: target}, nil
}

// RouteStopsByStation resolves a READ for all stops of stationCode
// across the cluster. If this Node is C or the owning leaf for
// stationCode, it queries locally; otherwise it forwards to C if C
// is healthy, or to the owning leaf.
func RouteStopsByStation(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, stationCode string) (StopsResponse, error) {
	meta, err := fragmentation.RequireBootstrapped(ctx, pool)
	if err != nil {
		return StopsResponse{}, err
	}

	owner := fragmentation.OwningLeaf(stationCode, meta.S0)
	if cfg.Self.IsCentral() || cfg.Self == owner {
		rows, err := QueryStopsByStation(ctx, pool, stationCode)
		if err != nil {
			return StopsResponse{}, err
		}
		return StopsResponse{Data: rows, ServedBy: cfg.Self}, nil
	}

	rows := make([]ddbms.Row, 0)
	path := "/internal/stops?station_code=" + url.QueryEscape(stationCode)
	target, err := fetchFromPeer(ctx, cfg, owner, path, &rows)
	if err != nil {
		return StopsResponse{}, err
	}
	return StopsResponse{Data: rows, ServedBy: target}, nil
}

// rowReader gives the 2PC coordinator the current value of a row, using the
// same routing as a user read.
type rowReader struct {
	cfg  *config.Config
	pool *pgxpool.Pool
}

// Get implements twopc.Reader.
func (rr rowReader) Get(ctx context.Context, stopID int64) (*ddbms.Row, error) {
	resp, err := RouteStopByID(ctx, rr.cfg, rr.pool, stopID)
	if err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

// NewCoordinator builds the 2PC coordinator the write routers use. local is
// this node's participant.
func NewCoordinator(cfg *config.Config, pool *pgxpool.Pool, local *twopc.Participant) *twopc.Coordinator {
	return &twopc.Coordinator{
		Cfg:   cfg,
		Pool:  pool,
		Local: local,
		Read:  rowReader{cfg: cfg, pool: pool},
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
