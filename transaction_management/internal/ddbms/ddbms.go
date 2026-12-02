// Package ddbms holds what the distributed layers share: the Row type and the
// peer health check. The layers themselves are its subpackages:
//
//   - fragmentation: which node owns a row, and the initial split.
//   - concurrency: local transactions and prepared transactions.
//   - twopc: atomic writes across nodes.
//   - replication: bringing a node that missed writes up to date.
//   - recovery: finishing transactions a crash interrupted.
//
// The complete design is described in docs/ddbms.md.
package ddbms
