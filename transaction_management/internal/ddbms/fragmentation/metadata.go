package fragmentation

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
)

// Metadata holds the per-node settings stored in the ddbms_meta table
// and sent in the body of POST /internal/bootstrap/meta.
//
// Fields:
//   - S0: the station_code boundary separating Leaf A (< S0) and Leaf B (>= S0).
//   - IDBase: a multiple of 3 above max(stop_id), used to seed stop_id_seq.
//   - IsBootstrapped: true once initial fragmentation has finished on this node.
type Metadata struct {
	S0             string `json:"s0"`
	IDBase         int64  `json:"id_base"`
	IsBootstrapped bool   `json:"is_bootstrapped"`
}

// ApplyMetadata writes a node's bootstrap settings into its own database
// in a single local transaction. It upserts ddbms_meta, creates stop_id_seq
// with this node's offset (see NodeInsertOffset), and seeds
// replication_position to 0 for every peer in Sources(self).
//
// ApplyMetadata is idempotent, so it is safe to call both before streaming
// rows (IsBootstrapped = false) and after streaming finishes
// (IsBootstrapped = true), or again if an interrupted bootstrap is retried.
func ApplyMetadata(ctx context.Context, pool *pgxpool.Pool, self config.NodeID, m Metadata) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin apply metadata tx: %w", err)
	}
	defer tx.Rollback(ctx)

	entries := [][2]string{
		{"s0", m.S0},
		{"id_base", strconv.FormatInt(m.IDBase, 10)},
		{"bootstrapped", strconv.FormatBool(m.IsBootstrapped)},
	}
	for _, e := range entries {
		if _, err := tx.Exec(ctx, queryUpsertMeta, e[0], e[1]); err != nil {
			return fmt.Errorf("upsert ddbms_meta %q: %w", e[0], err)
		}
	}

	start := m.IDBase + NodeInsertOffset(self)
	seqSQL := fmt.Sprintf("CREATE SEQUENCE IF NOT EXISTS stop_id_seq START WITH %d INCREMENT BY 3", start)
	if _, err := tx.Exec(ctx, seqSQL); err != nil {
		return fmt.Errorf("create stop_id_seq: %w", err)
	}

	for _, src := range Sources(self) {
		if _, err := tx.Exec(ctx, querySeedReplicationPos, string(src)); err != nil {
			return fmt.Errorf("seed replication_position for %s: %w", src, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit apply metadata tx: %w", err)
	}
	return nil
}
