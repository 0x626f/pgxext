package pgxext

import (
	"context"
	"errors"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TransactionOption configures Transact.
type TransactionOption func(*transactionOptions)

type transactionOptions struct {
	attempts int
	options  pgx.TxOptions
}

// WithTransactionAttempts sets the maximum number of fn calls, including the
// first attempt. Transact defaults to three attempts; values below one fail.
func WithTransactionAttempts(attempts int) TransactionOption {
	return func(options *transactionOptions) { options.attempts = attempts }
}

// WithTransactionOptions configures the isolation level and access mode.
func WithTransactionOptions(value pgx.TxOptions) TransactionOption {
	return func(options *transactionOptions) { options.options = value }
}

// Transact commits on nil and rolls back on error or panic. It retries the
// entire callback on serialization failures and deadlocks, including failures
// at commit. The callback must tolerate repeated execution and defer external
// side effects until Transact succeeds.
func (source *DataSource) Transact(
	ctx context.Context,
	fn func(pgx.Tx) error,
	options ...TransactionOption,
) error {
	settings := transactionOptions{attempts: 3}
	for _, option := range options {
		option(&settings)
	}
	if settings.attempts < 1 || fn == nil {
		return errors.New("pgxext: invalid transaction options or callback")
	}
	if source == nil || source.Pool == nil {
		return errors.New("pgxext: data source is not open")
	}
	var err error
	for range settings.attempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = source.transact(ctx, fn, settings.options)
		postgresError, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || postgresError.Code != "40001" && postgresError.Code != "40P01" {
			return err
		}
	}
	return err
}

func (source *DataSource) transact(ctx context.Context, fn func(pgx.Tx) error, options pgx.TxOptions) error {
	tx, err := source.NewCustomTransaction(ctx, options)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Lock takes a transaction-scoped advisory lock shared by all callers of key.
func Lock(ctx context.Context, tx pgx.Tx, key string) error {
	if tx == nil || reflect.ValueOf(tx).Kind() == reflect.Pointer && reflect.ValueOf(tx).IsNil() {
		return errors.New("pgxext: nil transaction")
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}
