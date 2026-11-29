package repository

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

const maxBindParameters = 65535

type builtStatement struct {
	sql  string
	args []any
}

// Queue builds statement once, including its hooks, and adds it to batch.
// Read results in queue order through pgx.BatchResults.Exec, Query or QueryRow.
// A batch holds individual statements; use Execute for automatic insert chunking.
func Queue(batch *pgx.Batch, statement Statement) (*pgx.QueuedQuery, error) {
	if batch == nil {
		return nil, errors.New("repository: nil batch")
	}
	sql, args, err := statement.Build()
	if err != nil {
		return nil, err
	}
	if len(args) > maxBindParameters {
		return nil, errors.New("repository: batch statement exceeds PostgreSQL bind limit; use Execute")
	}
	return batch.Queue(sql, args...), nil
}

func (query *InsertQuery[T]) statements() ([]builtStatement, error) {
	if len(query.entities) == 0 && len(query.sets) == 0 {
		_, _, err := query.Build()
		return nil, err
	}
	hooked, err := query.hooked()
	if err != nil {
		return nil, err
	}
	return hooked.chunks()
}

func (query *InsertQuery[T]) chunks() ([]builtStatement, error) {
	sql, args, err := query.build()
	if err != nil {
		return nil, err
	}
	if len(args) <= maxBindParameters {
		return []builtStatement{{sql: sql, args: args}}, nil
	}
	if len(query.entities) < 2 {
		return nil, errors.New("repository: one insert row exceeds PostgreSQL bind limit")
	}
	var statements []builtStatement
	for entities := range slices.Chunk(query.entities, (len(query.entities)+1)/2) {
		chunk := *query
		chunk.entities = entities
		built, err := chunk.chunks()
		if err != nil {
			return nil, err
		}
		statements = append(statements, built...)
	}
	return statements, nil
}

func withStatements(
	ctx context.Context,
	statement Statement,
	transactions []pgx.Tx,
	run func(session, builtStatement) error,
) error {
	var statements []builtStatement
	if chunked, ok := statement.(interface {
		statements() ([]builtStatement, error)
	}); ok {
		built, err := chunked.statements()
		if err != nil {
			return err
		}
		statements = built
	} else {
		sql, args, err := statement.Build()
		if err != nil {
			return err
		}
		statements = []builtStatement{{sql: sql, args: args}}
	}
	session, err := newSession(statement.dataSource(), transactions)
	if err != nil {
		return err
	}
	owned := len(statements) > 1 && session.tx == nil
	if owned {
		session.tx, err = session.source.NewTransaction(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = session.tx.Rollback(context.WithoutCancel(ctx)) }()
	}
	for _, built := range statements {
		if err := run(session, built); err != nil {
			return err
		}
	}
	if owned {
		return session.tx.Commit(ctx)
	}
	return nil
}
