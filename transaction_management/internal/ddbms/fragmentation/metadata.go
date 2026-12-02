package fragmentation

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
)

// ErrNotBootstrapped is returned when a node has not completed initial
// fragmentation yet.
var ErrNotBootstrapped = errors.New("node is not bootstrapped")

// metadataCache holds each pool's Metadata once its node is bootstrapped,
// so that s0 is not read from the database on every request. It maps
// *pgxpool.Pool to *atomic.Pointer[Metadata]. ApplyMetadata discards the
// pointer, so a load that started earlier cannot put stale metadata back.
var metadataCache sync.Map

// Metadata holds the per-node settings stored in the ddbms_meta table
// and sent in the body of POST /internal/bootstrap/meta.
type Metadata struct {
	S0             string `json:"s0"`
	IDBase         int64  `json:"id_base"`
	IsBootstrapped bool   `json:"is_bootstrapped"`
}

// ApplyMetadata writes a node's bootstrap settings into its own
// database in a single local transaction. It upserts ddbms_meta,
// creates stop_id_seq with this node's offset (see NodeInsertOffset),
// and seeds replication_position to 0 for every peer in
// Sources(self).
//
// ApplyMetadata is idempotent, so it is safe to call both before
// streaming rows (IsBootstrapped = false) and after streaming
// finishes (IsBootstrapped = true), or again if an interrupted
// bootstrap is retried.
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
	seqSQL := fmt.Sprintf(queryCreateStopIDSeq, start)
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
	metadataCache.Delete(pool) // the next RequireBootstrapped reloads it
	return nil
}

// LoadMetadata reads the node's settings from ddbms_meta and returns
// them as a Metadata struct. If the table is empty (before bootstrap),
// it returns a zero-value Metadata (IsBootstrapped = false) and nil.
func LoadMetadata(ctx context.Context, pool *pgxpool.Pool) (*Metadata, error) {
	var m Metadata

	rows, err := pool.Query(ctx, queryLoadMeta)
	if err != nil {
		return nil, fmt.Errorf("load metadata: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return nil, fmt.Errorf("scan ddbms_meta row: %w", err)
		}
		switch key {
		case "s0":
			m.S0 = val
		case "id_base":
			idBase, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parse ddbms_meta id_base %q: %w", val, err)
			}
			m.IDBase = idBase
		case "bootstrapped":
			bootstrapped, err := strconv.ParseBool(val)
			if err != nil {
				return nil, fmt.Errorf("parse ddbms_meta bootstrapped %q: %w", val, err)
			}
			m.IsBootstrapped = bootstrapped
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ddbms_meta rows: %w", err)
	}

	return &m, nil
}

// RequireBootstrapped returns the node's metadata, or ErrNotBootstrapped if
// initial fragmentation has not completed yet.
//
// Bootstrapped metadata is read from the database once and then served from
// memory until ApplyMetadata changes it. A node that is not bootstrapped is
// not cached, so it notices a bootstrap that happens after it started.
func RequireBootstrapped(ctx context.Context, pool *pgxpool.Pool) (*Metadata, error) {
	// Take the slot before reading the database (see metadataCache).
	v, _ := metadataCache.LoadOrStore(pool, new(atomic.Pointer[Metadata]))
	slot := v.(*atomic.Pointer[Metadata])
	if cached := slot.Load(); cached != nil {
		meta := *cached // a copy, so callers can't change the cache
		return &meta, nil
	}

	meta, err := LoadMetadata(ctx, pool)
	if err != nil {
		return nil, err
	}
	if !meta.IsBootstrapped {
		return nil, ErrNotBootstrapped
	}
	cached := *meta
	slot.Store(&cached)
	return meta, nil
}
