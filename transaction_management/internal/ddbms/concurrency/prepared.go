package concurrency

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// IsPrepared reports whether gid is a prepared transaction of this database.
func IsPrepared(ctx context.Context, pool *pgxpool.Pool, gid string) (bool, error) {
	var prepared bool
	if err := pool.QueryRow(ctx, queryIsPrepared, gid).Scan(&prepared); err != nil {
		return false, fmt.Errorf("check whether %s is prepared: %w", gid, err)
	}
	return prepared, nil
}

// CommitPrepared commits gid. It succeeds without doing anything if gid is not
// prepared, because it was already resolved.
func CommitPrepared(ctx context.Context, pool *pgxpool.Pool, gid string) error {
	return resolve(ctx, pool, queryCommitPrepared, gid)
}

// RollbackPrepared rolls gid back, with the same idempotency as CommitPrepared.
// An unknown gid is a success.
func RollbackPrepared(ctx context.Context, pool *pgxpool.Pool, gid string) error {
	return resolve(ctx, pool, queryRollbackPrepared, gid)
}

// resolve ends the prepared transaction gid with the statement made from
// template, which is queryCommitPrepared or queryRollbackPrepared.
func resolve(ctx context.Context, pool *pgxpool.Pool, template, gid string) error {
	if err := checkGID(gid); err != nil {
		return err
	}

	prepared, err := IsPrepared(ctx, pool, gid)
	if err != nil || !prepared {
		return err
	}

	_, err = pool.Exec(ctx, fmt.Sprintf(template, gid))

	// A concurrent retry may have resolved gid since the check above.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == codeUndefinedGID {
		return nil
	}
	return err
}
