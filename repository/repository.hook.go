package repository

import (
	"fmt"
	"slices"
)

// OnSelect calls the OnSelect hook of every hook in order and returns the
// first error, for an entity that combines entity properties.
func OnSelect[T IEntity](query *SelectQuery[T], hooks ...IEntityHook[T]) error {
	return runHooks(hooks, func(hook IEntityHook[T]) error { return hook.OnSelect(query) })
}

// OnInsert calls the OnInsert hook of every hook in order and returns the
// first error, for an entity that combines entity properties.
func OnInsert[T IEntity](query *InsertQuery[T], hooks ...IEntityHook[T]) error {
	return runHooks(hooks, func(hook IEntityHook[T]) error { return hook.OnInsert(query) })
}

// OnUpdate calls the OnUpdate hook of every hook in order and returns the
// first error, for an entity that combines entity properties.
func OnUpdate[T IEntity](query *UpdateQuery[T], hooks ...IEntityHook[T]) error {
	return runHooks(hooks, func(hook IEntityHook[T]) error { return hook.OnUpdate(query) })
}

// OnDelete calls the OnDelete hook of every hook in order and returns the
// first error, for an entity that combines entity properties.
func OnDelete[T IEntity](query *DeleteQuery[T], hooks ...IEntityHook[T]) error {
	return runHooks(hooks, func(hook IEntityHook[T]) error { return hook.OnDelete(query) })
}

func runHooks[T IEntity](hooks []IEntityHook[T], run func(IEntityHook[T]) error) error {
	for _, hook := range hooks {
		if err := run(hook); err != nil {
			return err
		}
	}
	return nil
}

// hooked returns a copy of query with the entity's OnSelect hook applied, or
// query itself when the entity has no hooks. Every slice of the copy is
// clipped, so the appends of the hook's builder calls never reach the
// caller's query.
func (query *SelectQuery[T]) hooked() (*SelectQuery[T], error) {
	if query.repo.onSelect == nil {
		return query, nil
	}
	hooked := *query
	hooked.ctes = slices.Clip(query.ctes)
	hooked.columns = slices.Clip(query.columns)
	hooked.omitted = slices.Clip(query.omitted)
	hooked.expressions = slices.Clip(query.expressions)
	hooked.joins = slices.Clip(query.joins)
	hooked.wheres = slices.Clip(query.wheres)
	hooked.orders = slices.Clip(query.orders)
	hooked.lock.of = slices.Clip(query.lock.of)
	if err := query.repo.onSelect(&hooked); err != nil {
		return nil, fmt.Errorf("%s repository: OnSelect: %w", query.repo.table, err)
	}
	return &hooked, nil
}

// hooked returns a copy of query with the entity's OnInsert hook applied. The
// conflict clause is copied too, since its builder methods change it in place.
func (query *InsertQuery[T]) hooked() (*InsertQuery[T], error) {
	if query.repo.onInsert == nil {
		return query, nil
	}
	hooked := *query
	hooked.sets = slices.Clip(query.sets)
	hooked.entities = slices.Clip(query.entities)
	hooked.omitted = slices.Clip(query.omitted)
	hooked.returning.properties = slices.Clip(query.returning.properties)
	hooked.returning.expressions = slices.Clip(query.returning.expressions)
	if query.conflict != nil {
		conflict := *query.conflict
		conflict.target = slices.Clip(conflict.target)
		hooked.conflict = &conflict
	}
	if err := query.repo.onInsert(&hooked); err != nil {
		return nil, fmt.Errorf("%s repository: OnInsert: %w", query.repo.table, err)
	}
	return &hooked, nil
}

// hooked returns a copy of query with the entity's OnUpdate hook applied.
func (query *UpdateQuery[T]) hooked() (*UpdateQuery[T], error) {
	if query.repo.onUpdate == nil {
		return query, nil
	}
	hooked := *query
	hooked.ctes = slices.Clip(query.ctes)
	hooked.sets = slices.Clip(query.sets)
	hooked.from = slices.Clip(query.from)
	hooked.wheres = slices.Clip(query.wheres)
	hooked.returning.properties = slices.Clip(query.returning.properties)
	hooked.returning.expressions = slices.Clip(query.returning.expressions)
	if err := query.repo.onUpdate(&hooked); err != nil {
		return nil, fmt.Errorf("%s repository: OnUpdate: %w", query.repo.table, err)
	}
	return &hooked, nil
}

// hooked returns a copy of query with the entity's OnDelete hook applied.
func (query *DeleteQuery[T]) hooked() (*DeleteQuery[T], error) {
	if query.repo.onDelete == nil {
		return query, nil
	}
	hooked := *query
	hooked.ctes = slices.Clip(query.ctes)
	hooked.wheres = slices.Clip(query.wheres)
	hooked.returning.properties = slices.Clip(query.returning.properties)
	hooked.returning.expressions = slices.Clip(query.returning.expressions)
	if err := query.repo.onDelete(&hooked); err != nil {
		return nil, fmt.Errorf("%s repository: OnDelete: %w", query.repo.table, err)
	}
	return &hooked, nil
}
