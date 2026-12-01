// Package concurrency is the only place the DDBMS opens write transactions. It
// gives every one of them the same isolation rules and lets two-phase commit
// leave them prepared until a decision arrives.
//
// # Design Considerations
//
//   - Every local transaction runs at READ COMMITTED, so readers never block and
//     a second writer waits for the row lock instead of failing.
//   - Every one has a lock_timeout of LockTimeout, which bounds how long a write
//     can wait, for example on a row held by an in-doubt transaction.
//
// # Lifecycle of a write
//
//  1. Begin opens a LocalTx on its own connection.
//  2. Apply (and Exec) change data inside it.
//  3. Prepare ends it with PREPARE TRANSACTION, or Rollback abandons it. Either
//     one releases the connection.
//  4. A prepared transaction keeps its row locks until CommitPrepared or
//     RollbackPrepared resolves it, from any connection, even after a crash.
//     Both succeed if it was already resolved, so retries are safe.
//
// # Global transaction identifiers
//
// A gid is "<site>-<number>", for example "site3-1042". PostgreSQL does not
// accept it as a $n parameter, so it is built into the SQL text, and only after
// checkGID has accepted it.
package concurrency

import (
	"fmt"
	"regexp"
)

// LockTimeout is the lock_timeout of every local transaction. The
// coordinator's HTTP timeout must be longer than this.
const LockTimeout = "5s"

// gidPattern is what a gid must match before it is put into SQL text.
var gidPattern = regexp.MustCompile(`^site[123]-[0-9]+$`)

// checkGID rejects a gid that is unsafe to put into SQL text.
func checkGID(gid string) error {
	if !gidPattern.MatchString(gid) {
		return fmt.Errorf("invalid gid %q", gid)
	}
	return nil
}
