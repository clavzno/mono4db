package ddbms

import "time"

// A Row is a struct that holds a Row in the schema. Both ArrivalTime
// and DepartureTime are nullable.
type Row struct {
	StopID        int64      `json:"stop_id"`
	RdtID         int64      `json:"rdt_id"`
	ArrivalTime   *time.Time `json:"arrival_time"`
	DepartureTime *time.Time `json:"departure_time"`
	StationCode   string     `json:"station_code"`
}
