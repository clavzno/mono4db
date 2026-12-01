// Package fragmentation decides which nodes hold which rows, and performs the
// initial split of the data.
//
// # Fragmentation Predicate
//
// C holds every row. The leaves hold disjoint horizontal fragments of it:
//
//	A: station_code <  s0
//	B: station_code >= s0
//
// Strings are compared in byte order, in Go and (with COLLATE "C") in SQL. Using
// the database's default collation would route a row to one leaf and store it on
// the other. s0 is the row-weighted median station_code.
//
// # Participants and Targets
//
//   - Participants (writes): C and the owning leaf. An update that moves a row
//     across s0 involves all three: C updates, the old leaf deletes and the new
//     leaf inserts.
//   - ReadTargets (reads): C if it is up, otherwise the leaves that can hold the
//     rows.
//
// # Fragmentation on Startup (bootstrap)
//
// POST /admin/bootstrap on C:
//
//  1. computes s0 and id_base (the smallest multiple of 3 above max(stop_id)),
//  2. sends them to both leaves,
//  3. streams each leaf its fragment in batches,
//  4. marks every node bootstrapped, last.
//
// Each step can be repeated, so an interrupted bootstrap is simply run again.
//
// # Avoiding PK Collision
//
// Each node creates stop_id_seq starting at id_base + 1, 2 or 3 and stepping by
// 3, so no two nodes ever generate the same stop_id.
//
// # Metadata
//
// s0 and id_base live in ddbms_meta. RequireBootstrapped caches them in memory
// once the node is bootstrapped; ApplyMetadata clears the cache.
package fragmentation
