package crud

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/ddbms"
	"transaction_management/internal/testutil"
)

// inTx runs f in a transaction that is committed if f succeeds.
func inTx(t *testing.T, pool *pgxpool.Pool, f func(context.Context, pgx.Tx) error) error {
	t.Helper()
	ctx := testCtx(t)
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return f(ctx, tx) })
}

func TestLocalQueries(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testCtx(t)
	arrival := time.Date(2025, 11, 1, 10, 30, 15, 123456000, time.UTC)
	departure := arrival.Add(2 * time.Minute)
	full := ddbms.Row{StopID: 20, RdtID: 2, ArrivalTime: &arrival, DepartureTime: &departure, StationCode: "ASD"}
	nulls := ddbms.Row{StopID: 10, RdtID: 1, StationCode: "ASD"}
	other := ddbms.Row{StopID: 15, RdtID: 3, StationCode: "asd"}

	insert := func(row ddbms.Row) (got ddbms.Row, err error) {
		err = inTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			got, err = QueryInsertStop(ctx, tx, row)
			return err
		})
		return got, err
	}

	t.Run("empty table", func(t *testing.T) {
		if _, err := QueryStopByID(ctx, pool, 1); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("QueryStopByID error = %v, want pgx.ErrNoRows", err)
		}
		rows, err := QueryStopsByStation(ctx, pool, "ASD")
		if err != nil {
			t.Fatal(err)
		}
		if rows == nil || len(rows) != 0 {
			t.Errorf("rows = %#v, want empty non-nil slice", rows)
		}
	})

	// Inserted out of stop_id order on purpose.
	for _, row := range []ddbms.Row{full, other, nulls} {
		got, err := insert(row)
		if err != nil {
			t.Fatalf("insert %d: %v", row.StopID, err)
		}
		if !reflect.DeepEqual(got, row) {
			t.Fatalf("insert returned %+v, want %+v", got, row)
		}
	}

	t.Run("get", func(t *testing.T) {
		for _, want := range []ddbms.Row{full, nulls} {
			got, err := QueryStopByID(ctx, pool, want.StopID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
		}
	})

	t.Run("list is ordered and matches the exact code", func(t *testing.T) {
		got, err := QueryStopsByStation(ctx, pool, "ASD")
		if err != nil {
			t.Fatal(err)
		}
		if want := []ddbms.Row{nulls, full}; !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	t.Run("duplicate insert fails", func(t *testing.T) {
		if _, err := insert(full); err == nil {
			t.Error("inserting an existing stop_id succeeded")
		}
	})

	t.Run("update", func(t *testing.T) {
		want := ddbms.Row{StopID: full.StopID, RdtID: 9, StationCode: "ZL"}
		var got ddbms.Row
		err := inTx(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			got, err = QueryUpdateStop(ctx, tx, want)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		stored, err := QueryStopByID(ctx, pool, want.StopID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(stored, want) {
			t.Errorf("returned %+v, stored %+v, want %+v", got, stored, want)
		}
	})

	t.Run("update of a missing row", func(t *testing.T) {
		err := inTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := QueryUpdateStop(ctx, tx, ddbms.Row{StopID: 999, RdtID: 1, StationCode: "A"})
			return err
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("error = %v, want pgx.ErrNoRows", err)
		}
	})

	t.Run("rolled back delete keeps the row", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := QueryDeleteStop(ctx, tx, nulls.StopID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := QueryStopByID(ctx, pool, nulls.StopID); err != nil {
			t.Errorf("row gone after rollback: %v", err)
		}
	})

	t.Run("delete", func(t *testing.T) {
		del := func() error {
			return inTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				return QueryDeleteStop(ctx, tx, nulls.StopID)
			})
		}
		if err := del(); err != nil {
			t.Fatal(err)
		}
		if _, err := QueryStopByID(ctx, pool, nulls.StopID); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("after delete, error = %v, want pgx.ErrNoRows", err)
		}
		if err := del(); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("second delete error = %v, want pgx.ErrNoRows", err)
		}
	})
}
