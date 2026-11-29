package repository

import (
	"context"
	"reflect"

	"github.com/0x626f/pgxext"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Statement is a built query bound to its repository's DataSource. Every
// query of this package is a Statement; Collect and CollectOne run one into a
// type other than the repository's entity.
type Statement interface {
	// Build returns the statement's SQL and arguments without running it, for
	// a pgx.Batch or composition with hand-written SQL.
	Build() (string, []any, error)
	dataSource() *pgxext.DataSource
}

// Collect runs statement and scans every row into R by column name. Every
// column must map to a field of R. The statement runs on tx when one is
// given, otherwise on the repository's DataSource.
func Collect[R any](ctx context.Context, statement Statement, tx ...pgx.Tx) ([]*R, error) {
	results := []*R{}
	err := withStatements(ctx, statement, tx, func(session session, built builtStatement) error {
		rows, err := session.query(ctx, built.sql, built.args...)
		if err != nil {
			return err
		}
		collected, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[R])
		results = append(results, collected...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// CollectOne runs statement like Collect and returns its only row. It returns
// ErrNotFound for no rows and ErrMultipleRows for more than one.
func CollectOne[R any](ctx context.Context, statement Statement, tx ...pgx.Tx) (*R, error) {
	results, err := Collect[R](ctx, statement, tx...)
	if err != nil {
		return nil, err
	}
	return only(results)
}

// only returns the single element of results.
func only[T any](results []*T) (*T, error) {
	switch len(results) {
	case 0:
		return nil, ErrNotFound
	case 1:
		return results[0], nil
	default:
		return nil, ErrMultipleRows
	}
}

// collectReturning runs a statement with a RETURNING clause and scans its
// rows into T, leniently when only some properties are returned.
func collectReturning[T any](ctx context.Context, statement Statement, returning returningClause, tx []pgx.Tx) ([]*T, error) {
	results := []*T{}
	err := withStatements(ctx, statement, tx, func(session session, built builtStatement) error {
		rows, err := session.query(ctx, built.sql, built.args...)
		if err != nil {
			return err
		}
		collected, err := collectEntities[T](rows, returning.partial())
		results = append(results, collected...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// collectEntities scans every row into T by column name. A lenient scan
// leaves the fields of T without a column at their zero value, for queries
// that select only some properties.
func collectEntities[T any](rows pgx.Rows, lenient bool) ([]*T, error) {
	if lenient {
		return pgx.CollectRows(rows, pgx.RowToAddrOfStructByNameLax[T])
	}
	return pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[T])
}

// session runs statements on a transaction, or on the DataSource when the
// caller gave none.
type session struct {
	source *pgxext.DataSource
	tx     pgx.Tx
}

// newSession selects where a statement runs from the optional transaction
// passed to an execution method: none runs on source, one runs on it, a nil
// transaction or more than one is an error so a statement never silently runs
// outside the transaction the caller meant.
func newSession(source *pgxext.DataSource, tx []pgx.Tx) (session, error) {
	switch len(tx) {
	case 0:
		if source == nil {
			return session{}, ErrNilDataSource
		}
		return session{source: source}, nil
	case 1:
		if isNil(tx[0]) {
			return session{}, ErrNilTransaction
		}
		return session{tx: tx[0]}, nil
	default:
		return session{}, ErrMultipleTransactions
	}
}

func (session session) exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if session.tx != nil {
		return session.tx.Exec(ctx, sql, args...)
	}
	return session.source.Exec(ctx, sql, args...)
}

func (session session) query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if session.tx != nil {
		return session.tx.Query(ctx, sql, args...)
	}
	return session.source.Query(ctx, sql, args...)
}

func (session session) queryRow(ctx context.Context, sql string, args ...any) (pgx.Row, error) {
	if session.tx != nil {
		return session.tx.QueryRow(ctx, sql, args...), nil
	}
	return session.source.QueryRow(ctx, sql, args...)
}

// isNil reports whether tx is nil, including a typed nil pointer such as
// (*pgxpool.Tx)(nil), which would panic on its first call.
func isNil(tx pgx.Tx) bool {
	if tx == nil {
		return true
	}
	value := reflect.ValueOf(tx)
	return value.Kind() == reflect.Pointer && value.IsNil()
}
