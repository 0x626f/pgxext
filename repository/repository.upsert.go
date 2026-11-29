package repository

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// UpsertOn selects natural conflict columns. Unless DoUpdate or DoNothing
// overrides it, all inserted non-key columns are assigned from EXCLUDED.
func (query *InsertQuery[T]) UpsertOn(properties ...Property) *InsertQuery[T] {
	query.upsert = true
	return query.OnConflict(properties...)
}

func (query *InsertQuery[T]) resolvedConflict() *conflictClause {
	if !query.upsert || query.conflict == nil || query.conflict.nothing || query.conflict.update != nil {
		return query.conflict
	}
	conflict := *query.conflict
	primary := query.repo.primaryKeys()
	update := &ConflictUpdate{}
	for _, property := range query.insertColumns() {
		if !slices.Contains(primary, property) && !slices.Contains(conflict.target, property) {
			update.SetExcluded(property)
		}
	}
	if len(update.sets) == 0 {
		conflict.nothing = true
	} else {
		conflict.update = update
	}
	return &conflict
}

// Keys returns one entity per input row in input order, populated with its
// migrate:"pk" columns. It reads conflict rows even when a DO UPDATE WHERE
// guard skipped them. Writes and reads share the caller's transaction, or a
// transaction opened and committed here. Keys does not change the input rows.
func (query *InsertQuery[T]) Keys(
	ctx context.Context,
	transactions ...pgx.Tx,
) ([]*T, error) {
	if !query.upsert || query.conflict == nil || len(query.conflict.target) == 0 {
		return nil, errors.New("repository: Keys needs UpsertOn columns")
	}
	primary := query.repo.primaryKeys()
	if len(primary) == 0 {
		return nil, errors.New("repository: Keys needs migrate:pk columns")
	}
	hooked, err := query.hooked()
	if err != nil {
		return nil, err
	}
	// Freeze hooks so the write and readback use the same proposed values.
	repository := *query.repo
	repository.onInsert = nil
	hookedCopy := *hooked
	hookedCopy.repo = &repository
	hooked = &hookedCopy
	if err := hooked.validate(); err != nil {
		return nil, err
	}
	session, err := newSession(query.repo.DataSource, transactions)
	if err != nil {
		return nil, err
	}
	owned := session.tx == nil
	if owned {
		session.tx, err = session.source.NewTransaction(ctx)
		if err != nil {
			return nil, err
		}
		defer func() { _ = session.tx.Rollback(context.WithoutCancel(ctx)) }()
	}
	if _, err := hooked.Execute(ctx, session.tx); err != nil {
		return nil, err
	}
	results := make([]*T, 0, max(len(hooked.entities), 1))
	for row := range max(len(hooked.entities), 1) {
		read := query.repo.Select().Columns(primary...)
		for _, property := range hooked.conflict.target {
			value, err := hooked.columnValue(row, property)
			if err != nil {
				return nil, err
			}
			read.WhereExpression(Raw(property+" IS NOT DISTINCT FROM ?", value))
		}
		if hooked.conflict.predicate != nil {
			read.WhereExpression(*hooked.conflict.predicate)
		}
		entity, err := read.One(ctx, session.tx)
		if err != nil {
			return nil, err
		}
		results = append(results, entity)
	}
	if owned {
		if err := session.tx.Commit(ctx); err != nil {
			return nil, err
		}
	}
	return results, nil
}

func (repository *Repository[T]) primaryKeys() []Property {
	entityType := reflect.TypeFor[T]()
	if entityType.Kind() == reflect.Pointer {
		entityType = entityType.Elem()
	}
	var primary []Property
	for _, property := range repository.properties {
		field := entityType.FieldByIndex(repository.fields[property])
		if slices.ContainsFunc(strings.Split(field.Tag.Get("migrate"), ";"), func(option string) bool { return strings.TrimSpace(option) == "pk" }) {
			primary = append(primary, property)
		}
	}
	return primary
}
