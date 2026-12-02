// Package replication brings a node that missed writes up to date by shipping row
// images from the nodes that hold copies of its rows.
//
// # Actions on Node Failure
//
// The coordinator runs 2PC on the others and tells them what the down node would
// have done. Inside the same transaction as the data (LogForDown):
//
//   - C logs for a down leaf,
//   - a leaf logs for a down C, for its own rows.
//
// Because the entry is part of the prepared transaction, it commits or rolls back
// with the data. replication_log is locked in EXCLUSIVE mode until then, so seq
// follows commit order; otherwise a reader could skip past a late commit.
//
// # Catching Up Failed Node
//
// A recovering node asks each source (C for a leaf) for
// GET /internal/log?dest=<self>&after=<last seq>. It applies each entry and
// advances its position in one transaction, so nothing is skipped or applied
// twice. It reports healthy only after every source returns an empty page, so all
// of its sources must be up.
//
// Asking with after=p also acknowledges everything up to p, which the source then
// deletes.
//
// After it is healthy the node keeps pulling every PullInterval, to pick up
// entries from coordinators that checked its health just before it returned.
//
// # Limitations
//
//   - An entry pulled late can overwrite a newer write to the same row. Closing
//     that window needs per-row versions.
package replication
