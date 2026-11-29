package config

// NodeID identifies a node.
type NodeID string

// The three nodes.
const (
	Central NodeID = "site1"
	LeafA   NodeID = "site2"
	LeafB   NodeID = "site3"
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

// OtherLeaf returns the sibling leaf node (LeafB for LeafA, LeafA for LeafB).
// It panics if id is not a leaf node.
func (id NodeID) OtherLeaf() NodeID {
	switch id {
	case LeafA:
		return LeafB
	case LeafB:
		return LeafA
	default:
		panic("unknown node: " + string(id))
	}
}
