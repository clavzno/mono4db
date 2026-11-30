package crud

import (
	"errors"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
	"transaction_management/internal/ddbms/twopc"
)

// Sentinel errors returned by distributed routing (router.go) and
// mapped to HTTP status codes by the handlers (handlers.go).
var (
	// ErrNotBootstrapped indicates the node has not finished initial fragmentation.
	ErrNotBootstrapped = fragmentation.ErrNotBootstrapped
	// ErrUnavailable indicates no reachable peer could serve the request.
	ErrUnavailable = errors.New("required node is unavailable")
	// ErrNotFound indicates the requested stop_id does not exist in the cluster.
	ErrNotFound = errors.New("stop not found")
	// ErrAborted indicates a distributed write transaction was aborted (e.g. lock timeout).
	ErrAborted = twopc.ErrAborted
	// ErrNotImplemented indicates a write path awaiting the 2PC coordinator.
	ErrNotImplemented = twopc.ErrNotImplemented
)

// StopInput is the JSON body accepted by POST /api/stops and PUT /api/stops/{stop_id}.
// Users never supply stop_id; inserts generate it from stop_id_seq and updates take it
// from the URL path.
type StopInput struct {
	RdtID         int64      `json:"rdt_id"`
	ArrivalTime   *time.Time `json:"arrival_time"`
	DepartureTime *time.Time `json:"departure_time"`
	StationCode   string     `json:"station_code"`
	HoldMS        int        `json:"hold_ms,omitempty"`
}

// StopResponse is the JSON body of GET /api/stops/{stop_id}.
type StopResponse struct {
	Data     ddbms.Row     `json:"data"`
	ServedBy config.NodeID `json:"served_by"`
}

// StopsResponse is the JSON body of GET /api/stops?station_code=:code.
type StopsResponse struct {
	Data     []ddbms.Row   `json:"data"`
	ServedBy config.NodeID `json:"served_by"`
}

// WriteResponse is the JSON body of POST, PUT, and DELETE /api/stops endpoints.
type WriteResponse struct {
	Data         *ddbms.Row      `json:"data,omitempty"`
	GID          string          `json:"gid"`
	Participants []config.NodeID `json:"participants"`
	Down         []config.NodeID `json:"down,omitempty"`
	Decision     string          `json:"decision"`
}
