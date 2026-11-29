package fragmentation

// SQL queries used by initial fragmentation and node metadata
// management.
const (
	// queryUpsertMeta inserts or updates a single (key, value) entry in
	// ddbms_meta. Parameters: $1 = key, $2 = value.
	queryUpsertMeta = `
		INSERT INTO ddbms_meta (key, value)
		VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value
	`

	// queryLoadMeta fetches every (key, value) pair stored in
	// ddbms_meta so the node can reconstruct its Metadata struct.
	queryLoadMeta = `
		SELECT key, value FROM ddbms_meta
	`

	// querySeedReplicationPos initializes a node's replication_position
	// entry for a source peer ($1) to 0 during bootstrap. Existing rows
	// are left untouched so re-running bootstrap never resets progress.
	querySeedReplicationPos = `
		INSERT INTO replication_position (source, last_seq)
		VALUES ($1, 0)
		ON CONFLICT (source) DO NOTHING
	`

	// queryCreateStopIDSeq is a fmt.Sprintf template that creates this
	// node's stop_id_seq sequence starting at id_base + NodeInsertOffset(self)
	// with step 3. PostgreSQL does not accept $1 parameters in CREATE SEQUENCE,
	// so the typed int64 start value is formatted with %d.
	queryCreateStopIDSeq = `
		CREATE SEQUENCE IF NOT EXISTS stop_id_seq START WITH %d INCREMENT BY 3
	`

	// queryComputeS0 computes the row-weighted median station_code on
	// C so each leaf receives as close to half the rows as whole
	// stations allow.
	queryComputeS0 = `
		WITH s AS (
			SELECT station_code, count(*) AS n
			FROM stop GROUP BY station_code
		), c AS (
			SELECT station_code,
			       sum(n) OVER (ORDER BY station_code COLLATE "C") - n AS rows_before
			FROM s
		)
		SELECT station_code FROM c
		ORDER BY abs(rows_before - (SELECT count(*) FROM stop) / 2.0),
		         station_code COLLATE "C"
		LIMIT 1
	`

	// queryCountFragments counts the rows belonging to Leaf A (< s0) and
	// Leaf B (>= s0) on C. Used when Bootstrap is re-invoked on an
	// already-bootstrapped cluster.
	queryCountFragments = `
		SELECT
			count(*) FILTER (WHERE station_code COLLATE "C" < $1),
			count(*) FILTER (WHERE station_code COLLATE "C" >= $1)
		FROM stop
	`

	// queryComputeIDBase computes the smallest multiple of 3 strictly
	// greater than max(stop_id) on C, used to seed each node's
	// stop_id_seq.
	queryComputeIDBase = `
		SELECT ((COALESCE(max(stop_id), 0) / 3) + 1) * 3 FROM stop
	`

	// querySelectFragmentA reads a batch of Leaf A's rows
	// (station_code < s0) on C using keyset pagination ordered by
	// stop_id. Parameters: $1 = s0, $2 = last stop_id sent,
	// $3 = batch limit.
	querySelectFragmentA = `
		SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
		FROM stop
		WHERE station_code COLLATE "C" < $1 AND stop_id > $2
		ORDER BY stop_id
		LIMIT $3
	`

	// querySelectFragmentB reads a batch of Leaf B's rows
	// (station_code >= s0) on C using keyset pagination ordered by
	// stop_id. Parameters: $1 = s0, $2 = last stop_id sent,
	// $3 = batch limit.
	querySelectFragmentB = `
		SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
		FROM stop
		WHERE station_code COLLATE "C" >= $1 AND stop_id > $2
		ORDER BY stop_id
		LIMIT $3
	`

	// queryInsertStopBatch inserts a batch of stop rows in a single
	// statement using unnest, skipping rows that already exist so an
	// interrupted bootstrap can be retried. Parameters: $1 = stop_ids,
	// $2 = rdt_ids, $3 = arrival_times, $4 = departure_times,
	// $5 = station_codes.
	queryInsertStopBatch = `
		INSERT INTO stop (stop_id, rdt_id, arrival_time, departure_time, station_code)
		SELECT * FROM unnest($1::bigint[], $2::bigint[], $3::timestamp[], $4::timestamp[], $5::text[])
		ON CONFLICT (stop_id) DO NOTHING
	`
)
