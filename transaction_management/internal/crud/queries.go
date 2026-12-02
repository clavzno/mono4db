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

	// for RouteInfo and EditRouteTime pages
	// queryRouteStops fetches all stops from the local node, including unset times.
	queryRouteStops = `
					SELECT stop_id, rdt_id, arrival_time, departure_time, station_code
					FROM stop
					`

	// queryInsertStop inserts a new stop row and returns it via RETURNING.
	// Parameters: $1 = stop_id, $2 = rdt_id, $3 = arrival_time,
	// $4 = departure_time, $5 = station_code.
	queryInsertStop = `
					INSERT INTO stop (stop_id, rdt_id, arrival_time, departure_time, station_code)
					VALUES ($1, $2, $3, $4, $5)
					RETURNING stop_id, rdt_id, arrival_time, departure_time, station_code
					`

	// queryUpdateStop updates an existing stop row by stop_id and returns it
	// via RETURNING.
	// Parameters: $1 = stop_id, $2 = rdt_id, $3 = arrival_time,
	// $4 = departure_time, $5 = station_code.
	queryUpdateStop = `
					UPDATE stop
					SET rdt_id = $2,
						arrival_time = $3,
						departure_time = $4,
						station_code = $5
					WHERE stop_id = $1
					RETURNING stop_id, rdt_id, arrival_time, departure_time, station_code
					`

	// queryDeleteStop deletes a stop row by stop_id.
	// Parameters: $1 = stop_id.
	queryDeleteStop = `DELETE FROM stop WHERE stop_id = $1`
)
