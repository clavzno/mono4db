package fragmentation

import (
	"fmt"

	"transaction_management/internal/config"
	"transaction_management/internal/ddbms"
)

// OpKind says what a write does to its row.
type OpKind string

// The three kinds of write.
const (
	OpInsert OpKind = "insert"
	OpUpdate OpKind = "update"
	OpDelete OpKind = "delete"
)

// Op is one single-row write. It travels between nodes in PREPARE.
type Op struct {
	Kind   OpKind     `json:"kind"`
	StopID int64      `json:"stop_id"`
	Row    *ddbms.Row `json:"row,omitempty"`
}

// Participants returns P(q), the nodes that must apply op, each with the
// operation it has to run. old is the row before the write (nil for inserts).
// It ignores which nodes are up; the coordinator splits that out.
//
// C always runs op unchanged. An update that moves the row across s0 becomes a
// delete on the old leaf and an insert on the new one.
func Participants(op Op, old *ddbms.Row, s0 string) (map[config.NodeID]Op, error) {
	if err := validate(op, old); err != nil {
		return nil, err
	}

	parts := map[config.NodeID]Op{config.Central: op}
	switch op.Kind {
	case OpInsert:
		parts[OwningLeaf(op.Row.StationCode, s0)] = op
	case OpDelete:
		parts[OwningLeaf(old.StationCode, s0)] = op
	case OpUpdate:
		from, to := OwningLeaf(old.StationCode, s0), OwningLeaf(op.Row.StationCode, s0)
		if from == to {
			parts[from] = op
		} else {
			parts[from] = Op{Kind: OpDelete, StopID: op.StopID}
			parts[to] = Op{Kind: OpInsert, StopID: op.StopID, Row: op.Row}
		}
	}
	return parts, nil
}

// validate rejects operations that Participants can't route.
func validate(op Op, old *ddbms.Row) error {
	switch op.Kind {
	case OpInsert, OpUpdate, OpDelete:
	default:
		return fmt.Errorf("unknown operation %q", op.Kind)
	}
	if op.Kind != OpDelete {
		if op.Row == nil {
			return fmt.Errorf("%s has no row", op.Kind)
		}
		if op.Row.StopID != op.StopID {
			return fmt.Errorf("row has stop_id %d, operation has %d", op.Row.StopID, op.StopID)
		}
	}
	if op.Kind != OpInsert {
		if old == nil {
			return fmt.Errorf("%s needs the current row", op.Kind)
		}
		if old.StopID != op.StopID {
			return fmt.Errorf("current row has stop_id %d, operation has %d", old.StopID, op.StopID)
		}
	}
	return nil
}
