package twopc

// SQL used by the coordinator.
const (
	// queryNextStopID takes the next value of stop_id_seq.
	queryNextStopID = `SELECT nextval('stop_id_seq')`

	// queryNextGID takes the next value of gid_seq.
	queryNextGID = `SELECT nextval('gid_seq')`

	// queryLogStarted inserts a twopc_log row in state 'started'.
	// Parameters: $1 = gid, $2 = participants (text[]).
	queryLogStarted = `
		INSERT INTO twopc_log (gid, participants, state)
		VALUES ($1, $2, 'started')`

	// queryLogState updates a gid's state and updated_at.
	// Parameters: $1 = gid, $2 = state.
	queryLogState = `UPDATE twopc_log SET state = $2, updated_at = now() WHERE gid = $1`

	// queryLogRead reads a gid's state. Parameters: $1 = gid.
	queryLogRead = `SELECT state FROM twopc_log WHERE gid = $1`
)
