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
