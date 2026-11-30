package concurrency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms/fragmentation"
)

// LocalTx is one transaction on one pooled connection, managed by hand.
// It must end with exactly one call to Prepare or Rollback.
type LocalTx struct {
	conn *pgxpool.Conn
}

// Begin acquires a connection and opens a transaction on it.
func Begin(ctx context.Context, pool *pgxpool.Pool) (*LocalTx, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection: %w", err)
	}

	if _, err := conn.Exec(ctx, queryBegin); err != nil {
		conn.Release()
		return nil, fmt.Errorf("begin: %w", err)
	}

	t := &LocalTx{conn: conn}
	if _, err := conn.Exec(ctx, querySetLockTimeout); err != nil {
		t.Rollback()
		return nil, fmt.Errorf("set lock_timeout: %w", err)
	}
	return t, nil
}

// Exec runs a statement with no result rows inside the transaction.
func (t *LocalTx) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := t.conn.Exec(ctx, sql, args...)
	return err
}

// Apply runs one single-row operation and returns the row after the change as
// JSON (for a delete, the row that was removed). It returns ErrMissingRow if an
// update or delete matched nothing. On error the caller must call Rollback.
func (t *LocalTx) Apply(ctx context.Context, op fragmentation.Op) (json.RawMessage, error) {
	var query string
	var args []any

	switch op.Kind {
	case fragmentation.OpInsert, fragmentation.OpUpdate:
		if op.Row == nil {
			return nil, fmt.Errorf("%s of stop %d has no row", op.Kind, op.StopID)
		}
		query = queryInsert
		if op.Kind == fragmentation.OpUpdate {
			query = queryUpdate
		}
		r := op.Row
		args = []any{op.StopID, r.RdtID, r.ArrivalTime, r.DepartureTime, r.StationCode}
	case fragmentation.OpDelete:
		query = queryDelete
		args = []any{op.StopID}
	default:
		return nil, fmt.Errorf("unknown operation %q", op.Kind)
	}

	var image json.RawMessage
	err := t.conn.QueryRow(ctx, query, args...).Scan(&image)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMissingRow
	}
	if err != nil {
		return nil, err
	}
	return image, nil
}

// Prepare runs PREPARE TRANSACTION and releases the connection, whether or not
// it succeeds.
func (t *LocalTx) Prepare(ctx context.Context, gid string) error {
	if err := checkGID(gid); err != nil {
		t.Rollback()
		return err
	}
	defer t.release()

	tag, err := t.conn.Exec(ctx, fmt.Sprintf(queryPrepareTransaction, gid))
	if err != nil {
		return fmt.Errorf("prepare %s: %w", gid, err)
	}

	if tag.String() != "PREPARE TRANSACTION" {
		return fmt.Errorf("prepare %s: transaction was rolled back", gid)
	}
	return nil
}

// Rollback abandons the transaction and releases the connection. It does
// nothing if the transaction has already ended.
func (t *LocalTx) Rollback() {
	if t.conn == nil {
		return
	}
	defer t.release()
	_, _ = t.conn.Exec(context.Background(), "ROLLBACK")
}

// release returns the connection to the pool, once.
func (t *LocalTx) release() {
	t.conn.Release()
	t.conn = nil
}
