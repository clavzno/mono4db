// Package crud implements distributed CRUD operations on the stop table.
//
// In the documentation below, "Self" refers to the node where the query
// was received.
//
// # Architecture / How a Query Is Handled
//
// A query flows through three layers (top-down):
//
//  1. handler (handlers.go): Parses the HTTP input from the web
//     application and writes the JSON response and status code.
//  2. router (router.go): Routes the query to Self's local database if
//     possible; otherwise forwards it to the central node C (if healthy)
//     or to the sibling/owning leaf.
//  3. local (store.go): Executes the query locally on Self's database.
//     Think of this as the usual CRUD functions on a non-distributed DBMS.
//
// # Source Files
//
//   - handlers.go: Handle* HTTP handlers for /api/stops and
//     /internal/stops.
//   - router.go: Route* distributed read routing. Checks Self's local
//     database first, then falls back to C if healthy, else the sibling
//     or owning leaf.
//   - store.go: Query* local queries on Self's database.
//   - queries.go: SQL query constants used by store.go.
//   - types.go: Response structs (StopResponse, StopsResponse) and
//     sentinel errors.
package crud
