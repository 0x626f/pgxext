package pgxext

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestTransactRetriesSerializationFailuresAndDeadlocks(t *testing.T) {
	source := integrationDS(t)
	for _, code := range []string{"40001", "40P01"} {
		t.Run(code, func(t *testing.T) {
			attempts := 0
			err := source.Transact(t.Context(), func(tx pgx.Tx) error {
				attempts++
				if attempts == 1 {
					_, err := tx.Exec(t.Context(), "DO $$ BEGIN RAISE EXCEPTION 'forced retry' USING ERRCODE = '"+code+"'; END $$")
					return err
				}
				_, err := tx.Exec(t.Context(), "SELECT 1")
				return err
			}, WithTransactionAttempts(2), WithTransactionOptions(pgx.TxOptions{IsoLevel: pgx.Serializable}))
			if err != nil || attempts != 2 {
				t.Fatalf("attempts = %d, err = %v", attempts, err)
			}
			attempts = 0
			err = source.Transact(t.Context(), func(tx pgx.Tx) error {
				attempts++
				_, err := tx.Exec(t.Context(), "DO $$ BEGIN RAISE EXCEPTION 'forced retry' USING ERRCODE = '"+code+"'; END $$")
				return err
			}, WithTransactionAttempts(2))
			postgresError, ok := errors.AsType[*pgconn.PgError](err)
			if !ok || postgresError.Code != code || attempts != 2 {
				t.Fatalf("bounded retry attempts = %d, err = %v", attempts, err)
			}
		})
	}
	failure := errors.New("callback failure")
	attempts := 0
	if err := source.Transact(t.Context(), func(pgx.Tx) error { attempts++; return failure }); !errors.Is(err, failure) || attempts != 1 {
		t.Fatalf("non-retry attempts = %d, err = %v", attempts, err)
	}
}

func TestLockSerializesTwoTransactions(t *testing.T) {
	source := integrationDS(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, err := source.NewTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.WithoutCancel(ctx)) }()
	second, err := source.NewTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(context.WithoutCancel(ctx)) }()
	if err := Lock(ctx, first, "pgxext-transaction-test"); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	pid := second.Conn().PgConn().PID()
	go func() { result <- Lock(ctx, second, "pgxext-transaction-test") }()
	// Observe an actual waiting PostgreSQL lock before releasing the owner.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		row, err := source.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE pid = $1 AND locktype = 'advisory' AND NOT granted)", pid)
		if err == nil {
			err = row.Scan(&waiting)
		}
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("second transaction acquired early: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
