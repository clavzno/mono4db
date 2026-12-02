package replication

import (
	"encoding/json"
	"time"
)

// EntryOp is how a log entry is applied.
type EntryOp string

// The two kinds of log entry, matching the replication_log CHECK constraint.
const (
	EntryUpsert EntryOp = "upsert"
	EntryDelete EntryOp = "delete"
)

const (
	// pageSize is the most entries one GET /internal/log returns.
	pageSize = 500

	// PullInterval is how often a caught-up node pulls late entries.
	PullInterval = 5 * time.Second

	// trimLockTimeout keeps trimming from waiting on a prepared transaction.
	trimLockTimeout = "1s"

	// requestTimeout bounds one GET /internal/log.
	requestTimeout = 10 * time.Second

	// retryInterval is the pause after a failed pull during catch-up.
	retryInterval = 2 * time.Second

	// trimTimeout bounds one whole trim.
	trimTimeout = 2 * time.Second
)

// Entry is one replication_log row, as stored and as sent over HTTP.
type Entry struct {
	Seq     int64           `json:"seq"     db:"seq"`
	Op      EntryOp         `json:"op"      db:"op"`
	StopID  int64           `json:"stop_id" db:"stop_id"`
	Payload json.RawMessage `json:"payload" db:"payload"`
}
