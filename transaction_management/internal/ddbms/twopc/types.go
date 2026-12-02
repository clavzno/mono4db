package twopc

import (
	"context"
	"errors"
	"time"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
	"transaction_management/internal/ddbms/fragmentation"
)

// State is a gid's state in the coordinator log (twopc_log).
type State string

// The coordinator log states: started -> commit | abort -> done.
const (
	StateStarted State = "started"
	StateCommit  State = "commit"
	StateAbort   State = "abort"
	StateDone    State = "done"
)

// Decision is what Phase 2 sends. Its value is also the last segment of the
// endpoint path, /internal/2pc/<decision>.
type Decision string

// The two decisions.
const (
	DecisionCommit Decision = "commit"
	DecisionAbort  Decision = "abort"
)

// Vote values.
const (
	VoteYes = "YES"
	VoteNo  = "NO"
)

const (
	// requestTimeout bounds each 2PC request. It must exceed
	// concurrency.LockTimeout, so a waiting participant answers NO first.
	requestTimeout = 10 * time.Second

	// retryInterval is the pause between Phase 2 retries.
	retryInterval = time.Second

	// healthTimeout bounds one health check before Phase 1.
	healthTimeout = 3 * time.Second

	// logTimeout bounds one write to the coordinator log.
	logTimeout = 5 * time.Second
)

var (
	// ErrNotReady means this node is catching up or not bootstrapped.
	ErrNotReady = errors.New("node is catching up or not bootstrapped")
	// ErrAborted means a participant voted NO.
	ErrAborted = errors.New("transaction aborted")
	// ErrUnavailable means too many nodes are down to run the write.
	ErrUnavailable = fragmentation.ErrUnavailable
)

// PrepareRequest is the body of POST /internal/2pc/prepare.
type PrepareRequest struct {
	GID  string                             `json:"gid"`
	Ops  []fragmentation.Op                 `json:"ops,omitempty"` // for MakeRoute: the list of stops one db node must insert for a new route (in 1 transaction)
	Op   fragmentation.Op                   `json:"op"`
	Down map[config.NodeID]fragmentation.Op `json:"down"`
}

// Vote is the response to PREPARE: 200 with YES, or 409 with NO.
type Vote struct {
	Vote   string `json:"vote"`
	Reason string `json:"reason,omitempty"`
}

// FinishRequest is the body of POST /internal/2pc/commit and /abort.
type FinishRequest struct {
	GID string `json:"gid"`
}

// Result describes a finished Coordinate call.
type Result struct {
	GID          string
	Row          *ddbms.Row
	Participants []config.NodeID
	Down         []config.NodeID
	Decision     Decision
}

// Reader looks up a row's current value, wherever it is. It is an interface so
// that twopc doesn't import crud, which imports twopc.
type Reader interface {
	Get(ctx context.Context, stopID int64) (*ddbms.Row, error)
}
