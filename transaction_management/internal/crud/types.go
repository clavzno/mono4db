package crud

import (
	"errors"
	"time"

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

// TraceStep records one timestamped event while serving a read request.
type TraceStep struct {
	Step   string        `json:"step"`
	Node   config.NodeID `json:"node"`
	At     time.Time     `json:"at"`
	Detail string        `json:"detail,omitempty"`
}

// ReadTrace describes how a read request was routed and served.
type ReadTrace struct {
	ReceivedBy config.NodeID `json:"received_by"`
	ServedBy   config.NodeID `json:"served_by"`
	StartedAt  time.Time     `json:"started_at"`
	FinishedAt time.Time     `json:"finished_at"`
	Steps      []TraceStep   `json:"steps"`
}

// StopResponse is the JSON body of GET /api/stops/{stop_id}.
type StopResponse struct {
	Data  ddbms.Row `json:"data"`
	Trace ReadTrace `json:"trace"`
}

// StopsResponse is the JSON body of GET /api/stops?station_code=:code.
type StopsResponse struct {
	Data  []ddbms.Row `json:"data"`
	Trace ReadTrace   `json:"trace"`
}
