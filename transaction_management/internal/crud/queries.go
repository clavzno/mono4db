package crud

// SQL queries used by local CRUD operations on the stop table.
const (
	// queryStopByID fetches a single stop row by stop_id.
	// Parameters: $1 = stop_id.
	queryStopByID = `
					SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
					FROM stop 
					WHERE stop_id = $1
					`

	// queryStopsByStation fetches all stop rows for a station_code,
	// ordered by stop_id.
	// Parameters: $1 = station_code.
	queryStopsByStation = `
					SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
					FROM stop
					WHERE station_code = $1
					ORDER BY stop_id
					`

	// queryInsertStop inserts a new stop row and returns it via RETURNING.
	// Parameters: $1 = stop_id, $2 = rdt_id, $3 = arrival_time,
	// $4 = departure_time, $5 = station_code.
	queryInsertStop = ``

	// queryUpdateStop updates an existing stop row by stop_id and returns it
	// via RETURNING.
	// Parameters: $1 = stop_id, $2 = rdt_id, $3 = arrival_time,
	// $4 = departure_time, $5 = station_code.
	queryUpdateStop = ``

	// queryDeleteStop deletes a stop row by stop_id.
	// Parameters: $1 = stop_id.
	queryDeleteStop = ``
)
