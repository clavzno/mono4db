package config

// NodeID identifies a node.
type NodeID string

// The three nodes.
const (
	Central NodeID = "site1" // C, holds every row
	LeafA   NodeID = "site2" // A, holds fragment A
	LeafB   NodeID = "site3" // B, holds fragment B
)

// AllNodes lists every node in the order C, A, B.
var AllNodes = []NodeID{Central, LeafA, LeafB}

var nodeNames = map[NodeID]string{
	Central: "C",
	LeafA:   "A",
	LeafB:   "B",
}

// Valid reports whether id is one of the three nodes.
func (id NodeID) Valid() bool {
	_, ok := nodeNames[id]
	return ok
}

// IsCentral reports whether id is the central node.
func (id NodeID) IsCentral() bool { return id == Central }

// Name returns the node's name in the docs: "C", "A" or "B".
func (id NodeID) Name() string { return nodeNames[id] }
