package fragmentation

import (
	"transaction_management/internal/config"
)

// For some INSERT query on node N, NodeInsertOffset is called in the
// assignment of the Primary Key of the INSERTed Row. This is to avoid
// Primary Key Collisions with concurrent transactions without making
// the nodes coordinate with one another.
func NodeInsertOffset(id config.NodeID) int64 {
	switch id {
	case config.Central:
		return 1
	case config.LeafA:
		return 2
	case config.LeafB:
		return 3
	default:
		panic("unknown node: " + string(id))
	}
}

// For some stationCode, OwningLeaf returns the Leaf Node (i.e., it
// does not include the Central Node) that has the Row with that
// stationCode.
func OwningLeaf(stationCode, s0 string) config.NodeID {
	if stationCode < s0 {
		return config.LeafA
	}
	return config.LeafB
}

// For some Node with id as its NodeID, this returns the other Nodes
// that contain at least one Row of that Node.
func Sources(id config.NodeID) []config.NodeID {
	switch id {
	case config.Central:
		return []config.NodeID{config.LeafA, config.LeafB}
	case config.LeafA, config.LeafB:
		return []config.NodeID{config.Central}
	default:
		panic("unknown node: " + string(id))
	}
}
