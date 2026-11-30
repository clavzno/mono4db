package concurrency

// SQL used by local transactions.
const (
	// queryBegin opens a READ COMMITTED transaction.
	queryBegin = `BEGIN ISOLATION LEVEL READ COMMITTED`

	// querySetLockTimeout sets LockTimeout for this transaction only
	// (SET LOCAL).
	querySetLockTimeout = "SET LOCAL lock_timeout = '" + LockTimeout + "'"

	// queryInsert inserts a row, RETURNING to_jsonb(stop.*).
	// Parameters: $1 = stop_id, $2 = rdt_id, $3 = arrival_time,
	// $4 = departure_time, $5 = station_code.
	queryInsert = `
		INSERT INTO stop (stop_id, rdt_id, arrival_time, departure_time, station_code)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING to_jsonb(stop.*)`

	// queryUpdate updates a row by stop_id, RETURNING to_jsonb(stop.*).
	// Parameters: as queryInsert.
	queryUpdate = `
		UPDATE stop
		SET rdt_id = $2, arrival_time = $3, departure_time = $4, station_code = $5
		WHERE stop_id = $1
		RETURNING to_jsonb(stop.*)`

	// queryDelete deletes a row, RETURNING to_jsonb(stop.*).
	// Parameters: $1 = stop_id.
	queryDelete = `
		DELETE FROM stop WHERE stop_id = $1
		RETURNING to_jsonb(stop.*)`

	// queryIsPrepared reports whether a gid is in pg_prepared_xacts for
	// current_database(). Parameters: $1 = gid.
	queryIsPrepared = `
		SELECT EXISTS (
			SELECT 1 FROM pg_prepared_xacts
			WHERE gid = $1 AND database = current_database()
		)`

	// The three statements below are fmt.Sprintf templates, because
	// PostgreSQL does not accept the gid as a $1 parameter. The gid MUST pass
	// checkGID before it is formatted in.

	// queryPrepareTransaction ends the current transaction, keeping it
	// prepared under the gid.
	queryPrepareTransaction = `PREPARE TRANSACTION '%s'`

	// queryCommitPrepared commits a prepared transaction.
	queryCommitPrepared = `COMMIT PREPARED '%s'`

	// queryRollbackPrepared rolls a prepared transaction back.
	queryRollbackPrepared = `ROLLBACK PREPARED '%s'`
)
