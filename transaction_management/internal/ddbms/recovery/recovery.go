// Package recovery finishes the 2PC transactions that a crash left behind. It has
// two jobs, one for each role a node can have had.
//
// # As coordinator
//
// At startup, before writes are accepted, LoadPending lists the entries in
// twopc_log that are not done, and RecoverCoordinator finishes each one:
//
//	started  no decision was made: log abort, then send ABORT
//	abort    send ABORT again
//	commit   send COMMIT again
//
// Only the participants logged for the gid are contacted.
//
// # As participant
//
// A prepared transaction with no decision is "in doubt". ResolveInDoubt asks the
// coordinator named by the gid prefix (GET /internal/2pc/status/{gid}):
//
//	commit            commit
//	abort, done, 404  roll back
//	started           wait
//	no answer         wait
//
// A node in doubt never decides on its own: it voted YES, and the coordinator may
// have decided either way. RetryInDoubt repeats this every RetryInterval.
package recovery
