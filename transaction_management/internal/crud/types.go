package crud

import (
	"errors"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
)

// Sentinel errors returned by distributed read routing (router.go) and
// mapped to HTTP status codes by the handlers (handlers.go).
var (
	ErrNotBootstrapped = errors.New("node is not bootstrapped")
	ErrUnavailable     = errors.New("required node is unavailable")
	ErrNotFound        = errors.New("stop not found")
)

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
