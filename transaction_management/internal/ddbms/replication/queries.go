package replication

import "transaction_management/internal/ddbms/concurrency"

// SQL used by catch-up replication.
const (
	// queryLockLog locks replication_log IN EXCLUSIVE MODE.
	queryLockLog = `LOCK TABLE replication_log IN EXCLUSIVE MODE`

	// queryAppend inserts a log entry. Parameters: $1 = gid, $2 = dest,
	// $3 = op, $4 = stop_id, $5 = payload.
	queryAppend = `
		INSERT INTO replication_log (gid, dest, op, stop_id, payload)
		VALUES ($1, $2, $3, $4, $5)`

	// queryPage selects seq, op, stop_id, payload for dest after a seq, in
	// seq order. Parameters: $1 = dest, $2 = after, $3 = limit.
	queryPage = `
		SELECT seq, op, stop_id, payload
		FROM replication_log
		WHERE dest = $1 AND seq > $2
		ORDER BY seq
		LIMIT $3`

	// queryTrim deletes acknowledged entries.
	// Parameters: $1 = dest, $2 = seq.
	queryTrim = `DELETE FROM replication_log WHERE dest = $1 AND seq <= $2`

	// queryPosition reads last_seq. Parameters: $1 = source.
	queryPosition = `SELECT last_seq FROM replication_position WHERE source = $1`

	// queryAdvance sets last_seq and updated_at.
	// Parameters: $1 = source, $2 = seq.
	queryAdvance = `UPDATE replication_position SET last_seq = $2, updated_at = now() WHERE source = $1`

	// queryUpsert upserts a row from jsonb_populate_record(NULL::stop, $1).
	// Parameters: $1 = payload.
	queryUpsert = `
		INSERT INTO stop
		SELECT * FROM jsonb_populate_record(NULL::stop, $1)
		ON CONFLICT (stop_id) DO UPDATE SET
			rdt_id = EXCLUDED.rdt_id,
			arrival_time = EXCLUDED.arrival_time,
			departure_time = EXCLUDED.departure_time,
			station_code = EXCLUDED.station_code`

	// queryDelete deletes a row. Parameters: $1 = stop_id.
	queryDelete = `DELETE FROM stop WHERE stop_id = $1`

	// querySetTrimTimeout limits how long trimming waits for a lock.
	querySetTrimTimeout = "SET LOCAL lock_timeout = '" + trimLockTimeout + "'"

	// querySetApplyTimeout gives applying an entry the same lock timeout as
	// every other local transaction.
	querySetApplyTimeout = "SET LOCAL lock_timeout = '" + concurrency.LockTimeout + "'"
)
