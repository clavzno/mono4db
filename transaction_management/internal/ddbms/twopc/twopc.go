// Package twopc makes a write atomic across nodes with two-phase commit. The node
// that received the request is the coordinator; it may or may not be one of the
// participants.
//
// # Algorithm
//
//  1. Complete the operation: a new stop_id for an insert, or the current row for
//     an update or delete.
//  2. Determine the participants for that Txn.
//  3. Health-check them. Down nodes are left out and later catch up. The write is
//     refused if some row would have no copy among the rest, or if C is down and
//     the row would move between leaves.
//  4. Log "started" with the active participants.
//  5. Phase 1: PREPARE them one at a time in the order C, A, B. The first NO
//     aborts. The fixed order prevents distributed deadlock.
//  6. Wait hold_ms, if given.
//  7. Log "commit". This is the decision: the transaction will now commit.
//  8. Reply to the user, and send COMMIT in the background until every
//     participant acknowledges, then log "done".
//
// # Participant
//
// PREPARE applies the operation in a local transaction, logs the change for any
// down node (package replication) and runs PREPARE TRANSACTION. Any failure is a
// NO vote. COMMIT and ABORT resolve the prepared transaction. All three may be
// repeated safely.
//
// # Coordinator log
//
// State Machine:
//
//	started -> commit | abort -> done
//
// Each write is committed on its own, never inside the data transaction. After a
// crash, package recovery finishes whatever is not done. A coordinator that has
// no record of a gid never committed it (presumed abort).
//
// # Blocking
//
// A participant that voted YES holds its locks until it learns the decision. If
// the coordinator is down, those rows stay locked until it returns, and other
// writes to them abort after the lock timeout. This is inherent in 2PC.
package twopc
