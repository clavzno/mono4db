package concurrency

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms/fragmentation"
)

func TestPrepare(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1, 2)

	t.Run("invisible until commit", func(t *testing.T) {
		gid := prepareOps(t, ctx, sut, updateOp(1, 11), deleteOp(2), insertOp(3, 33))
		checkReleased(t, sut)
		checkPrepared(t, ctx, obs, gid, true)
		checkRow(t, obs, 1, 10)
		checkRow(t, obs, 2, 10)
		checkRow(t, obs, 3, 0)

		if err := CommitPrepared(ctx, sut, gid); err != nil {
			t.Fatalf("CommitPrepared: %v", err)
		}
		checkRow(t, obs, 1, 11)
		checkRow(t, obs, 2, 0)
		checkRow(t, obs, 3, 33)
		checkPrepared(t, ctx, obs, gid, false)
	})

	t.Run("failed transaction is an error", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		apply(t, ctx, tx, updateOp(1, 50))
		if _, err := tx.Apply(ctx, insertOp(1, 50)); err == nil {
			t.Fatal("duplicate insert succeeded")
		}
		gid := newGID()
		err := tx.Prepare(ctx, gid)
		if err == nil {
			t.Fatal("Prepare of a failed transaction = nil: this would be a YES vote")
		}
		if !strings.Contains(err.Error(), gid) {
			t.Errorf("error %q does not name the gid", err)
		}
		checkPrepared(t, ctx, obs, gid, false)
		checkReleased(t, sut)
		checkRow(t, obs, 1, 11)
		tx.Rollback() // safe after a failed Prepare
	})

	t.Run("invalid gid rolls back", func(t *testing.T) {
		for _, gid := range append([]string{"", "site4-1"}, injectionGIDs...) {
			tx := begin(t, ctx, sut)
			apply(t, ctx, tx, updateOp(1, 60))
			if err := tx.Prepare(ctx, gid); err == nil {
				t.Fatalf("Prepare(%q) = nil, want an error", gid)
			}
			checkReleased(t, sut)
			tx.Rollback()
		}
		checkRow(t, obs, 1, 11) // also proves that table stop still exists
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := obs.Exec(short, `UPDATE stop SET rdt_id = 11 WHERE stop_id = 1`); err != nil {
			t.Errorf("row still locked: %v", err)
		}
		var n int
		if err := obs.QueryRow(ctx,
			`SELECT count(*) FROM pg_prepared_xacts WHERE database = current_database()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%d prepared transactions, want 0", n)
		}
	})

	t.Run("gid already in use", func(t *testing.T) {
		gid := prepareOps(t, ctx, sut, updateOp(1, 70))
		tx := begin(t, ctx, sut)
		apply(t, ctx, tx, insertOp(4, 44))
		if err := tx.Prepare(ctx, gid); err == nil {
			t.Fatal("second Prepare under the same gid succeeded")
		}
		checkReleased(t, sut)
		// The first one is intact and the second one left nothing behind.
		if err := CommitPrepared(ctx, sut, gid); err != nil {
			t.Fatal(err)
		}
		checkRow(t, obs, 1, 70)
		checkRow(t, obs, 4, 0)
	})

	t.Run("canceled context", func(t *testing.T) {
		tx := begin(t, ctx, sut)
		apply(t, ctx, tx, insertOp(5, 55))
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		gid := newGID()
		if err := tx.Prepare(canceled, gid); !errors.Is(err, context.Canceled) {
			t.Errorf("Prepare = %v, want context canceled", err)
		}
		checkReleased(t, sut)
		checkPrepared(t, ctx, obs, gid, false)
		checkRow(t, obs, 5, 0)
	})
}

// A prepared transaction outlives the pool that made it and is resolved from
// any other connection.
func TestResolveFromAnotherPool(t *testing.T) {
	_, obs := newPools(t)
	ctx := testCtx(t)

	for i, tt := range []struct {
		name    string
		finish  func(context.Context, *pgxpool.Pool, string) error
		wantRdt int64
	}{
		{"commit", CommitPrepared, 10},
		{"rollback", RollbackPrepared, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := int64(i + 1)
			first := openPool(t, obs, nil)
			gid := prepareOps(t, ctx, first, insertOp(id, 10))
			first.Close()

			second := openPool(t, obs, nil)
			checkPrepared(t, ctx, second, gid, true)
			// Retries after the first success must also succeed.
			for attempt := range 3 {
				if err := tt.finish(ctx, second, gid); err != nil {
					t.Fatalf("attempt %d: %v", attempt+1, err)
				}
				checkPrepared(t, ctx, second, gid, false)
				checkRow(t, obs, id, tt.wantRdt)
			}
			// The opposite decision on a resolved gid changes nothing.
			for _, f := range []func(context.Context, *pgxpool.Pool, string) error{CommitPrepared, RollbackPrepared} {
				if err := f(ctx, second, gid); err != nil {
					t.Errorf("resolve after resolution: %v", err)
				}
			}
			checkRow(t, obs, id, tt.wantRdt)
			checkReleased(t, second)
		})
	}
}

func TestUnknownGID(t *testing.T) {
	sut, _ := newPools(t)
	ctx := testCtx(t)
	gid := newGID()

	checkPrepared(t, ctx, sut, gid, false)
	if err := CommitPrepared(ctx, sut, gid); err != nil {
		t.Errorf("CommitPrepared of an unknown gid: %v", err)
	}
	if err := RollbackPrepared(ctx, sut, gid); err != nil {
		t.Errorf("RollbackPrepared of an unknown gid: %v", err)
	}
	// IsPrepared passes the gid as a parameter, so any text is just unknown.
	for _, bad := range []string{"", "site1-1' OR '1'='1", "'; DROP TABLE stop; --"} {
		checkPrepared(t, ctx, sut, bad, false)
	}
	checkReleased(t, sut)
}

// IsPrepared reports only this database's transactions, although
// pg_prepared_xacts lists the whole server's. So resolving a gid through
// another node's database must leave it alone.
func TestPreparedIsPerDatabase(t *testing.T) {
	mine, _ := newPools(t)
	other, _ := newPools(t)
	ctx := testCtx(t)

	gid := prepareOps(t, ctx, mine, insertOp(1, 10))
	checkPrepared(t, ctx, other, gid, false)
	if err := CommitPrepared(ctx, other, gid); err != nil {
		t.Errorf("CommitPrepared through another database: %v", err)
	}
	if err := RollbackPrepared(ctx, other, gid); err != nil {
		t.Errorf("RollbackPrepared through another database: %v", err)
	}
	checkPrepared(t, ctx, mine, gid, true)
}

// Another retry resolves the gid between the check and the statement.
func TestResolvedBetweenCheckAndStatement(t *testing.T) {
	_, obs := newPools(t)
	ctx := testCtx(t)

	for i, tt := range []struct {
		statement string
		finish    func(context.Context, *pgxpool.Pool, string) error
	}{
		{"COMMIT PREPARED", CommitPrepared},
		{"ROLLBACK PREPARED", RollbackPrepared},
	} {
		t.Run(tt.statement, func(t *testing.T) {
			var gid string
			var once sync.Once
			raced := false
			racing := openPool(t, obs, func(c *pgxpool.Config) {
				c.ConnConfig.Tracer = hookTracer{func(qctx context.Context, sql string) context.Context {
					if strings.HasPrefix(sql, tt.statement) {
						once.Do(func() {
							raced = true
							if err := tt.finish(ctx, obs, gid); err != nil {
								t.Errorf("competing resolution: %v", err)
							}
						})
					}
					return qctx
				}}
			})
			gid = prepareOps(t, ctx, racing, insertOp(int64(i+1), 10))

			if err := tt.finish(ctx, racing, gid); err != nil {
				t.Errorf("%s lost the race and returned %v, want nil", tt.statement, err)
			}
			if !raced {
				t.Fatal("the competing resolution never ran")
			}
			checkPrepared(t, ctx, obs, gid, false)
			checkReleased(t, racing)
		})
	}
}

// Concurrent retries of one decision. A call that overlaps the one doing the
// work may get PostgreSQL's "is busy" (55000) error: the gid is not resolved
// yet, so no ACK is due and the coordinator retries. Anything else is a bug.
func TestConcurrentRetries(t *testing.T) {
	_, obs := newPools(t)
	pool := openPool(t, obs, func(c *pgxpool.Config) { c.MaxConns = 12 })
	ctx := testCtx(t)

	for name, tt := range map[string]struct {
		finish  func(context.Context, *pgxpool.Pool, string) error
		id      int64
		wantRdt int64
	}{
		"commit":   {CommitPrepared, 1, 10},
		"rollback": {RollbackPrepared, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			busy := 0
			for round := range 10 {
				id := tt.id*100 + int64(round)
				gid := prepareOps(t, ctx, pool, insertOp(id, 10))

				const callers = 12
				errs := make([]error, callers)
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range callers {
					wg.Go(func() {
						<-start
						errs[i] = tt.finish(ctx, pool, gid)
					})
				}
				close(start)
				wg.Wait()

				succeeded := 0
				for _, err := range errs {
					var pgErr *pgconn.PgError
					switch {
					case err == nil:
						succeeded++
					case errors.As(err, &pgErr) && pgErr.Code == "55000":
						busy++
					default:
						t.Errorf("round %d: unexpected error: %v", round, err)
					}
				}
				if succeeded == 0 {
					t.Errorf("round %d: no caller succeeded", round)
				}
				if err := tt.finish(ctx, pool, gid); err != nil {
					t.Errorf("round %d: retry afterwards: %v", round, err)
				}
				checkPrepared(t, ctx, obs, gid, false)
				checkRow(t, obs, id, tt.wantRdt)
			}
			t.Logf("%d calls found the gid busy", busy)
			checkReleased(t, pool)
		})
	}
}
// A prepared transaction keeps its row locks: other writers give up after
// LockTimeout, while readers carry on and see the last committed version.
// Once it commits, its changes appear and the locks are gone.
func TestPreparedRowsBlockWritersNotReaders(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1, 2)
	gid := prepareOps(t, ctx, sut, updateOp(1, 11), deleteOp(2), insertOp(3, 33))

	checkRow(t, obs, 1, 10)
	checkRow(t, obs, 2, 10)
	checkRow(t, obs, 3, 0)

	// The writers run at once, so the test waits for one LockTimeout only.
	var wg sync.WaitGroup
	for name, op := range map[string]fragmentation.Op{
		"update of an updated row": updateOp(1, 99),
		"delete of a deleted row":  deleteOp(2),
		"insert of an inserted id": insertOp(3, 99),
	} {
		tx := begin(t, ctx, sut)
		wg.Go(func() {
			defer tx.Rollback()
			bounded, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			start := time.Now()
			_, err := tx.Apply(bounded, op)
			elapsed := time.Since(start)
			if err == nil || Reason(err) != "lock timeout" {
				t.Errorf("%s: err = %v, want reason \"lock timeout\"", name, err)
				return
			}
			if elapsed < 4500*time.Millisecond || elapsed > 9*time.Second {
				t.Errorf("%s: gave up after %v, want about %s", name, elapsed, LockTimeout)
			}
		})
	}
	waitForLockWaiter(t, ctx, obs)
	checkRow(t, obs, 1, 10) // readers are not queued behind waiting writers
	wg.Wait()

	// Before the commit: still prepared, still invisible, no connection leaked.
	checkPrepared(t, ctx, obs, gid, true)
	checkRow(t, obs, 1, 10)
	checkRow(t, obs, 2, 10)
	checkRow(t, obs, 3, 0)
	checkReleased(t, sut)

	// After the commit: the prepared changes become visible and the gid is gone.
	if err := CommitPrepared(ctx, sut, gid); err != nil {
		t.Fatalf("CommitPrepared: %v", err)
	}
	checkPrepared(t, ctx, obs, gid, false)
	checkRow(t, obs, 1, 11) // update is visible
	checkRow(t, obs, 2, 0)  // delete is visible
	checkRow(t, obs, 3, 33) // insert is visible

	// The row locks are released: writers that timed out before now go through.
	for name, op := range map[string]fragmentation.Op{
		"update of a committed row": updateOp(1, 12),
		"insert of a free id":       insertOp(2, 22), // id 2 was deleted
	} {
		tx := begin(t, ctx, sut)
		fast, cancel := context.WithTimeout(ctx, 2*time.Second) // well under LockTimeout
		if _, err := tx.Apply(fast, op); err != nil {
			t.Errorf("%s after the commit: err = %v, want success", name, err)
		}
		cancel()
		tx.Rollback() // leave the committed data as it is
	}
	checkRow(t, obs, 1, 11)
	checkRow(t, obs, 2, 0)
	checkReleased(t, sut)
}

// Under READ COMMITTED a second writer waits, then applies its change on top of
// the committed one instead of failing.
func TestSecondWriterContinuesAfterCommit(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1)
	first := prepareOps(t, ctx, sut, updateOp(1, 100))

	second := begin(t, ctx, sut)
	done := make(chan error, 1)
	go func() {
		done <- second.Exec(ctx, `UPDATE stop SET rdt_id = rdt_id + 1 WHERE stop_id = 1`)
	}()
	waitForLockWaiter(t, ctx, obs)
	if err := CommitPrepared(ctx, sut, first); err != nil {
		t.Fatalf("CommitPrepared: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second writer: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("second writer still blocked after the commit")
	}
	gid := prepareGID(t, ctx, second)
	if err := CommitPrepared(ctx, sut, gid); err != nil {
		t.Fatalf("CommitPrepared: %v", err)
	}
	checkRow(t, obs, 1, 101)
}

// A real deadlock between two local transactions is reported as "deadlock".
func TestDeadlockReason(t *testing.T) {
	sut, obs := newPools(t)
	ctx := testCtx(t)
	seed(t, ctx, obs, 1, 2)

	a, b := begin(t, ctx, sut), begin(t, ctx, sut)
	apply(t, ctx, a, updateOp(1, 11))
	apply(t, ctx, b, updateOp(2, 22))

	// Each now wants the other's row. The victim rolls back at once, which lets
	// the other one finish.
	results := make(chan error, 2)
	cross := func(tx *LocalTx, op fragmentation.Op) {
		_, err := tx.Apply(ctx, op)
		tx.Rollback()
		results <- err
	}
	go cross(a, updateOp(2, 12))
	go cross(b, updateOp(1, 21))

	var failures []string
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				failures = append(failures, Reason(err))
			}
		case <-time.After(12 * time.Second):
			t.Fatal("deadlocked writers never returned")
		}
	}
	if len(failures) != 1 || failures[0] != "deadlock" {
		t.Errorf("failure reasons = %q, want exactly one \"deadlock\"", failures)
	}
	checkReleased(t, sut)
}
