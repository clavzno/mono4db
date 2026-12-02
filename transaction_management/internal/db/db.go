// Package db connects a node to its own PostgreSQL database.
//
// Each node has one pool, shared by every package. The pool connects lazily, so a
// node can start while its database is still down; the health check and the
// startup procedure retry until it answers.
//
// The database must run with max_prepared_transactions > 0, or two-phase commit
// cannot work. The tables are defined in db/schema.sql.
package db

import (
	"context"
	"fmt"
	"net"
	"net/url"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
)

// Open returns a connection pool for the database described by c. The pool
// connects lazily, so Open does not check that the database is reachable.
func Open(ctx context.Context, c config.DBConfig) (*pgxpool.Pool, error) {
	dsn := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.User, c.Password),
		Host:   net.JoinHostPort(c.Host, c.Port),
		Path:   c.Name,
	}
	pool, err := pgxpool.New(ctx, dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}
	return pool, nil
}
