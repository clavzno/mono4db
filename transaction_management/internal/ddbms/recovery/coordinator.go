package recovery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms/twopc"
)

// Pending is a coordinator log entry that is not done.
type Pending struct {
	GID          string
	Participants []config.NodeID
	State        twopc.State
}

// LoadPending lists this node's unfinished transactions. Call it at startup
// BEFORE the node accepts writes: a later call would also return transactions
// that are running normally, and recovery would abort them.
func LoadPending(ctx context.Context, c *twopc.Coordinator) ([]Pending, error) {
	rows, err := c.Pool.Query(ctx, queryPending)
	if err != nil {
		return nil, fmt.Errorf("load pending transactions: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Pending, error) {
		var p Pending
		var ids []string
		if err := row.Scan(&p.GID, &ids, &p.State); err != nil {
			return p, err
		}
		for _, id := range ids {
			p.Participants = append(p.Participants, config.NodeID(id))
		}
		return p, nil
	})
}

// RecoverCoordinator finishes every transaction in pending, each in its own
// goroutine so that one down node doesn't hold up the rest. It returns at once.
func RecoverCoordinator(c *twopc.Coordinator, pending []Pending) {
	for _, p := range pending {
		go func() {
			decision := twopc.DecisionCommit
			switch p.State {
			case twopc.StateStarted:
				for c.SetState(p.GID, twopc.StateAbort) != nil {
					time.Sleep(RetryInterval)
				}
				decision = twopc.DecisionAbort
			case twopc.StateAbort:
				decision = twopc.DecisionAbort
			}
			c.FinishAll(p.GID, p.Participants, decision)
		}()
	}
}
