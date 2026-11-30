package concurrency

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrMissingRow means an update or delete matched no row.
var ErrMissingRow = errors.New("missing row")

// SQLSTATE codes the DDBMS cares about.
const (
	codeLockTimeout  = "55P03"
	codeDeadlock     = "40P01"
	codeDuplicateKey = "23505"
	codeNotNull      = "23502"
	codeUndefinedGID = "42704" // COMMIT/ROLLBACK PREPARED of an unknown gid
)

// Reason turns an error into the reason reported with a NO vote.
func Reason(err error) string {
	if errors.Is(err, ErrMissingRow) {
		return "missing row"
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case codeLockTimeout:
			return "lock timeout"
		case codeDeadlock:
			return "deadlock"
		case codeDuplicateKey:
			return "duplicate key"
		case codeNotNull:
			return "NOT NULL violation"
		default:
			return pgErr.Code + ": " + pgErr.Message
		}
	}

	return err.Error()
}
