package fragmentation

import (
	"errors"

	"transaction_management/internal/config"
)

// ErrUnavailable means too many nodes are down to serve the request.
var ErrUnavailable = errors.New("required node is unavailable")

// ReadTargets returns R(q): the nodes to ask for a read, in order.
//
// stationCode is set for a lookup by station and nil for a lookup by stop_id.
// isUp reports whether a node can serve reads; it is only called for the nodes
// that matter, so leaves are not probed while C is up.
//
// complete is true if the targets cover every place the data could be. When it
// is false, not finding a row does not mean the row doesn't exist.
func ReadTargets(
	stationCode *string,
	s0 string,
	isUp func(config.NodeID) bool,
) (targets []config.NodeID, complete bool, err error) {
	if isUp(config.Central) {
		return []config.NodeID{config.Central}, true, nil
	}

	// C is down. A station lives on one leaf; a stop_id could be on either.
	needed := []config.NodeID{config.LeafA, config.LeafB}
	if stationCode != nil {
		needed = []config.NodeID{OwningLeaf(*stationCode, s0)}
	}
	for _, leaf := range needed {
		if isUp(leaf) {
			targets = append(targets, leaf)
		}
	}
	if len(targets) == 0 {
		return nil, false, ErrUnavailable
	}
	return targets, len(targets) == len(needed), nil
}
