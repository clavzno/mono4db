package recovery

// SQL used by 2PC recovery.
const (
	// queryStatus reads a gid's state from twopc_log. Parameters: $1 = gid.
	queryStatus = `SELECT state FROM twopc_log WHERE gid = $1`

	// queryPending lists gid, participants and state of every twopc_log row
	// that is not 'done'.
	queryPending = `SELECT gid, participants, state FROM twopc_log WHERE state <> 'done'`

	// queryPreparedGIDs lists the gids in pg_prepared_xacts for
	// current_database().
	queryPreparedGIDs = `SELECT gid FROM pg_prepared_xacts WHERE database = current_database()`
)
