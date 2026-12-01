// Package crud implements the distributed CRUD operations on the stop table.
// "Self" is the node that received the request. Any node accepts any request.
//
// # Layers
//
//  1. handlers.go parses HTTP input and writes the response and status code.
//  2. router.go decides where the request goes.
//  3. store.go runs single-node queries.
//
// # Reads
//
// Reads use no locks and no 2PC. If Self is caught up and holds the data, it
// answers itself. Otherwise fragmentation.ReadTargets picks the nodes: C if it is
// up, else the leaves that can hold the row. The response says which node
// answered (served_by).
//
// If a stop_id is not found but one of the nodes that could hold it did not
// answer, the result is 503, not 404: the row may exist.
//
// /internal/stops... reads only Self's data, never forwards, and answers 503
// while Self is catching up.
//
// # Writes
//
// Every write goes through twopc.Coordinator, which handles the participants,
// the locks and nodes that are down. hold_ms pauses it between the two phases.
//
// # Status codes
//
//	200/201  : done
//	400      : bad input
//	404      : no such stop
//	409      : a participant voted NO, so the write was aborted
//	503      : not bootstrapped, catching up, or too many nodes down
package crud
