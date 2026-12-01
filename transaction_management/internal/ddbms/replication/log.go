package replication

import (
	"context"
	"encoding/json"
	"fmt"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/concurrency"
	"transaction_management/internal/ddbms/fragmentation"
)

// LogForDown records, inside tx, the change each down node missed, so that it
// commits or rolls back together with the data. image is what tx.Apply
// returned.
func LogForDown(
	ctx context.Context,
	tx *concurrency.LocalTx,
	self config.NodeID,
	gid string,
	down map[config.NodeID]fragmentation.Op,
	image json.RawMessage,
) error {
	var dests []config.NodeID
	for _, d := range config.AllNodes {
		if _, ok := down[d]; ok && (self.IsCentral() || d.IsCentral()) {
			dests = append(dests, d)
		}
	}
	if len(dests) == 0 {
		return nil
	}

	if err := tx.Exec(ctx, queryLockLog); err != nil {
		return fmt.Errorf("lock replication_log: %w", err)
	}
	for _, d := range dests {
		op, payload := EntryUpsert, any(image)
		if down[d].Kind == fragmentation.OpDelete {
			op, payload = EntryDelete, nil
		}
		if err := tx.Exec(ctx, queryAppend, gid, string(d), string(op), down[d].StopID, payload); err != nil {
			return fmt.Errorf("log %s for %s: %w", gid, d.Name(), err)
		}
	}
	return nil
}
