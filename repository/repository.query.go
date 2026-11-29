package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/0x626f/pgxext"
	"github.com/jackc/pgx/v5"
)

// Every execution method (Execute, First, One, Exists, Count) takes an
// optional transaction: without one the statement runs on the repository's
// DataSource, with one it runs on that transaction. Building a statement never
// depends on the transaction.

// ── SelectQuery ───────────────────────────────────────────────────────────────

// SelectQuery builds SELECT queries.
type SelectQuery[T IEntity] struct {
	repo            *Repository[T]
	ctes            []CTEClause
	columns         []Property
	omitted         []Property
	expressions     []columnExpression
	onlyExpressions bool
	joins           []JoinClause
	wheres          []WhereClause
	orders          []orderClause
	limit           uint
	offset          uint
	lock            lockClause
}

// With adds a CTE. Arguments bind to "?" placeholders in sql as in Raw; a CTE
// without arguments is written verbatim.
func (query *SelectQuery[T]) With(name, sql string, args ...any) *SelectQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args})
	return query
}

// WithRecursive adds a recursive CTE. Arguments bind as in With.
func (query *SelectQuery[T]) WithRecursive(name, sql string, args ...any) *SelectQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args, recursive: true})
	return query
}

// Columns selects only props instead of every mapped property. Fields of T
// that are not selected keep their zero value. Calls accumulate.
func (query *SelectQuery[T]) Columns(props ...Property) *SelectQuery[T] {
	query.columns = append(query.columns, props...)
	return query
}

// ColumnExpression selects expression as alias. When alias is a property of
// T, the expression replaces that column; otherwise run the query with
// Collect to scan into a type that has the alias.
func (query *SelectQuery[T]) ColumnExpression(alias string, expression Expression) *SelectQuery[T] {
	query.expressions = append(query.expressions, columnExpression{alias: alias, expression: expression})
	return query
}

// Omit leaves props out of the selected columns, so their fields of T keep
// their zero value: Omit("private_key") never reads the column.
func (query *SelectQuery[T]) Omit(props ...Property) *SelectQuery[T] {
	query.omitted = append(query.omitted, props...)
	return query
}

// Where adds an AND condition. A value may be an Expression.
func (query *SelectQuery[T]) Where(prop Property, op Operator, values ...any) *SelectQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values})
	return query
}

// OrWhere adds an OR condition. A value may be an Expression.
func (query *SelectQuery[T]) OrWhere(prop Property, op Operator, values ...any) *SelectQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values, or: true})
	return query
}

// WhereExpression adds expression as an AND condition.
func (query *SelectQuery[T]) WhereExpression(expression Expression) *SelectQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, false))
	return query
}

// OrWhereExpression adds expression as an OR condition.
func (query *SelectQuery[T]) OrWhereExpression(expression Expression) *SelectQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, true))
	return query
}

// WhereGroup adds the conditions built by build, in parentheses, as an AND
// condition.
func (query *SelectQuery[T]) WhereGroup(build func(*Conditions)) *SelectQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, false))
	return query
}

// OrWhereGroup adds the conditions built by build, in parentheses, as an OR
// condition.
func (query *SelectQuery[T]) OrWhereGroup(build func(*Conditions)) *SelectQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, true))
	return query
}

// Join adds an INNER JOIN. The table, the alias and both sides of the
// condition must be identifiers or qualified identifiers.
func (query *SelectQuery[T]) Join(table, on string, op Operator, value string, alias ...string) *SelectQuery[T] {
	return query.appendJoin(Inner, table, on, op, value, alias...)
}

// LeftJoin adds a LEFT JOIN.
func (query *SelectQuery[T]) LeftJoin(table, on string, op Operator, value string, alias ...string) *SelectQuery[T] {
	return query.appendJoin(Left, table, on, op, value, alias...)
}

// RightJoin adds a RIGHT JOIN.
func (query *SelectQuery[T]) RightJoin(table, on string, op Operator, value string, alias ...string) *SelectQuery[T] {
	return query.appendJoin(Right, table, on, op, value, alias...)
}

// FullJoin adds a FULL JOIN.
func (query *SelectQuery[T]) FullJoin(table, on string, op Operator, value string, alias ...string) *SelectQuery[T] {
	return query.appendJoin(Full, table, on, op, value, alias...)
}

func (query *SelectQuery[T]) appendJoin(kind JoinType, table, on string, op Operator, value string, alias ...string) *SelectQuery[T] {
	j := JoinClause{kind: kind, table: table, on: on, op: op, value: value}
	if len(alias) > 0 {
		j.alias = alias[0]
	}
	query.joins = append(query.joins, j)
	return query
}

// OrderBy appends an ORDER BY key; calls accumulate in order:
// OrderBy("created_at", ASC).OrderBy("id", ASC).
func (query *SelectQuery[T]) OrderBy(prop Property, sort SortOption) *SelectQuery[T] {
	query.orders = append(query.orders, orderClause{property: prop, sort: sort})
	return query
}

// Limit sets LIMIT.
func (query *SelectQuery[T]) Limit(n uint) *SelectQuery[T] {
	query.limit = n
	return query
}

// Offset sets OFFSET.
func (query *SelectQuery[T]) Offset(n uint) *SelectQuery[T] {
	query.offset = n
	return query
}

// ForUpdate locks the selected rows with FOR UPDATE.
func (query *SelectQuery[T]) ForUpdate() *SelectQuery[T] {
	query.lock.strength = "FOR UPDATE"
	return query
}

// ForNoKeyUpdate locks the selected rows with FOR NO KEY UPDATE.
func (query *SelectQuery[T]) ForNoKeyUpdate() *SelectQuery[T] {
	query.lock.strength = "FOR NO KEY UPDATE"
	return query
}

// ForShare locks the selected rows with FOR SHARE.
func (query *SelectQuery[T]) ForShare() *SelectQuery[T] {
	query.lock.strength = "FOR SHARE"
	return query
}

// ForKeyShare locks the selected rows with FOR KEY SHARE.
func (query *SelectQuery[T]) ForKeyShare() *SelectQuery[T] {
	query.lock.strength = "FOR KEY SHARE"
	return query
}

// Of limits the row lock to tables (names or join aliases).
func (query *SelectQuery[T]) Of(tables ...string) *SelectQuery[T] {
	query.lock.of = append(query.lock.of, tables...)
	return query
}

// SkipLocked skips rows that another transaction has locked.
func (query *SelectQuery[T]) SkipLocked() *SelectQuery[T] {
	query.lock.wait = "SKIP LOCKED"
	return query
}

// NoWait fails instead of waiting for rows that another transaction has
// locked.
func (query *SelectQuery[T]) NoWait() *SelectQuery[T] {
	query.lock.wait = "NOWAIT"
	return query
}

// buildFrom builds FROM, JOIN, and WHERE SQL.
func (query *SelectQuery[T]) buildFrom(sb *strings.Builder, args *[]any) error {
	fmt.Fprintf(sb, " FROM %s", query.repo.table)

	for _, j := range query.joins {
		tableRef := j.table
		if j.alias != "" {
			tableRef = j.table + " AS " + j.alias
		}
		fmt.Fprintf(sb, " %s JOIN %s ON %s %s %s", j.kind, tableRef, j.on, j.op, j.value)
	}

	if clause, err := buildWhereSQL(query.wheres, args); err != nil {
		return err
	} else if clause != "" {
		fmt.Fprintf(sb, " %s", clause)
	}
	return nil
}

// selectedColumns returns the SELECT list: the chosen or mapped properties
// without the omitted ones, qualified by the table when the query joins,
// followed by the column expressions.
func (query *SelectQuery[T]) selectedColumns(args *[]any) ([]string, error) {
	properties := query.columns
	if query.onlyExpressions {
		properties = []Property{}
	}
	if properties == nil {
		properties = query.repo.properties
	}
	// A column expression replaces the property its alias names.
	properties = slices.DeleteFunc(slices.Clone(properties), func(property Property) bool {
		return slices.Contains(query.omitted, property) ||
			slices.ContainsFunc(query.expressions, func(column columnExpression) bool { return column.alias == property })
	})
	columns := make([]string, 0, len(properties)+len(query.expressions))
	for _, property := range properties {
		if len(query.joins) > 0 && !strings.Contains(property, ".") {
			property = query.repo.table + "." + property
		}
		columns = append(columns, property)
	}
	for _, column := range query.expressions {
		sql, err := column.expression.render(args)
		if err != nil {
			return nil, err
		}
		columns = append(columns, sql+" AS "+column.alias)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("repository: no columns to select from table %q", query.repo.table)
	}
	return columns, nil
}

// projected reports whether the query selects other than every mapped
// property, so rows are scanned leniently.
func (query *SelectQuery[T]) projected() bool {
	return query.onlyExpressions || query.columns != nil || len(query.omitted) > 0 || len(query.expressions) > 0
}

// buildSelectSQL builds SELECT SQL.
func (query *SelectQuery[T]) buildSelectSQL(limit uint) (string, []any, error) {
	var args []any
	var sb strings.Builder

	if err := query.validate(); err != nil {
		return "", nil, err
	}
	if err := query.lock.validate(); err != nil {
		return "", nil, err
	}

	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return "", nil, err
	}

	cols, err := query.selectedColumns(&args)
	if err != nil {
		return "", nil, err
	}
	fmt.Fprintf(&sb, "SELECT %s", strings.Join(cols, ", "))
	if err := query.buildFrom(&sb, &args); err != nil {
		return "", nil, err
	}

	if len(query.orders) > 0 {
		keys := make([]string, len(query.orders))
		for index, order := range query.orders {
			key := order.property
			if order.expression != nil {
				rendered, err := order.expression.render(&args)
				if err != nil {
					return "", nil, err
				}
				key = rendered
			}
			keys[index] = key + " " + order.sort.String()
		}
		fmt.Fprintf(&sb, " ORDER BY %s", strings.Join(keys, ", "))
	}
	if limit > 0 {
		fmt.Fprintf(&sb, " LIMIT %d", limit)
	}
	if query.offset > 0 {
		fmt.Fprintf(&sb, " OFFSET %d", query.offset)
	}
	query.lock.write(&sb)

	return sb.String(), args, nil
}

func (query *SelectQuery[T]) validate() error {
	properties := slices.Concat(query.columns, query.omitted)
	for _, order := range query.orders {
		if order.expression != nil {
			properties = append(properties, order.expression.properties...)
		} else {
			properties = append(properties, order.property)
		}
	}
	for _, column := range query.expressions {
		if !isIdentifier(column.alias) {
			return fmt.Errorf("%s repository: invalid column alias %q", query.repo.table, column.alias)
		}
		properties = append(properties, column.expression.properties...)
	}
	if err := query.repo.validateProperties(properties); err != nil {
		return err
	}
	for _, join := range query.joins {
		if err := query.repo.validateJoin(join); err != nil {
			return err
		}
	}
	return query.repo.validateProperties(whereProperties(query.wheres))
}

// Build returns the SELECT SQL and its arguments.
func (query *SelectQuery[T]) Build() (string, []any, error) {
	hooked, err := query.hooked()
	if err != nil {
		return "", nil, err
	}
	return hooked.buildSelectSQL(query.limit)
}

func (query *SelectQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// collect runs a SELECT built with limit and scans every row into T.
func (query *SelectQuery[T]) collect(ctx context.Context, limit uint, tx []pgx.Tx) ([]*T, error) {
	hooked, err := query.hooked()
	if err != nil {
		return nil, err
	}
	sql, args, err := hooked.buildSelectSQL(limit)
	if err != nil {
		return nil, err
	}
	session, err := newSession(query.repo.DataSource, tx)
	if err != nil {
		return nil, err
	}
	rows, err := session.query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return collectEntities[T](rows, hooked.projected())
}

// Execute runs the SELECT query.
func (query *SelectQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) ([]*T, error) {
	return query.collect(ctx, query.limit, tx)
}

// First returns the first matching row, or nil without an error when no row
// matches.
func (query *SelectQuery[T]) First(ctx context.Context, tx ...pgx.Tx) (*T, error) {
	results, err := query.collect(ctx, 1, tx)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// One returns the only matching row. It returns ErrNotFound when no row
// matches and ErrMultipleRows when more than one does.
func (query *SelectQuery[T]) One(ctx context.Context, tx ...pgx.Tx) (*T, error) {
	limit := uint(2)
	if query.limit == 1 {
		limit = 1
	}
	results, err := query.collect(ctx, limit, tx)
	if err != nil {
		return nil, err
	}
	return only(results)
}

// Exists reports whether any row matches. The selected columns, order, limit,
// offset and lock do not apply.
func (query *SelectQuery[T]) Exists(ctx context.Context, tx ...pgx.Tx) (bool, error) {
	var args []any
	var sb strings.Builder

	hooked, err := query.hooked()
	if err != nil {
		return false, err
	}
	if err := hooked.validate(); err != nil {
		return false, err
	}

	if err := writeCTESQL(&sb, hooked.ctes, &args); err != nil {
		return false, err
	}
	sb.WriteString("SELECT EXISTS(SELECT 1")
	if err := hooked.buildFrom(&sb, &args); err != nil {
		return false, err
	}
	sb.WriteString(")")

	var exists bool
	if err := query.scanRow(ctx, tx, sb.String(), args, &exists); err != nil {
		return false, err
	}
	return exists, nil
}

// Count returns the number of matching rows. The selected columns, order,
// limit, offset and lock do not apply.
func (query *SelectQuery[T]) Count(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	var args []any
	var sb strings.Builder

	hooked, err := query.hooked()
	if err != nil {
		return 0, err
	}
	if err := hooked.validate(); err != nil {
		return 0, err
	}

	if err := writeCTESQL(&sb, hooked.ctes, &args); err != nil {
		return 0, err
	}
	sb.WriteString("SELECT COUNT(*)")
	if err := hooked.buildFrom(&sb, &args); err != nil {
		return 0, err
	}

	var count int64
	if err := query.scanRow(ctx, tx, sb.String(), args, &count); err != nil {
		return 0, err
	}
	return count, nil
}

// scanRow runs sql and scans its single row into destination.
func (query *SelectQuery[T]) scanRow(ctx context.Context, tx []pgx.Tx, sql string, args []any, destination any) error {
	session, err := newSession(query.repo.DataSource, tx)
	if err != nil {
		return err
	}
	row, err := session.queryRow(ctx, sql, args...)
	if err != nil {
		return err
	}
	return row.Scan(destination)
}

// ── InsertQuery ───────────────────────────────────────────────────────────────

// InsertQuery builds INSERT queries, from Set values, from entities, or from
// both: Set then overrides or adds a column for every entity row.
type InsertQuery[T IEntity] struct {
	repo             *Repository[T]
	sets             []SetClause
	entities         []*T
	omitted          []Property
	conflictCols     []Property
	updateOnConflict []Property
	conflict         *conflictClause
	returning        returningClause
	upsert           bool
}

// Set adds a column value. The value may be an Expression.
func (query *InsertQuery[T]) Set(prop Property, value any) *InsertQuery[T] {
	query.sets = append(query.sets, SetClause{property: prop, value: value})
	return query
}

// Entity inserts every mapped property of entity, except the omitted ones.
func (query *InsertQuery[T]) Entity(entity *T) *InsertQuery[T] {
	query.entities = append(query.entities, entity)
	return query
}

// Entities inserts every entity as one row of a multi-row VALUES list.
func (query *InsertQuery[T]) Entities(entities ...*T) *InsertQuery[T] {
	query.entities = append(query.entities, entities...)
	return query
}

// Omit leaves props out of the entity columns, for columns that the database
// fills: Omit("id", "created_at").
func (query *InsertQuery[T]) Omit(props ...Property) *InsertQuery[T] {
	query.omitted = append(query.omitted, props...)
	return query
}

// UpdateOnConflict adds an upsert clause. It cannot be combined with
// OnConflict or OnConstraint.
func (query *InsertQuery[T]) UpdateOnConflict(conflictCols []Property, updateCols ...Property) *InsertQuery[T] {
	query.conflictCols = conflictCols
	query.updateOnConflict = updateCols
	return query
}

// OnConflict sets the conflict target to props, completed by DoNothing or
// DoUpdate.
func (query *InsertQuery[T]) OnConflict(props ...Property) *InsertQuery[T] {
	query.conflictClause().target = append(query.conflictClause().target, props...)
	return query
}

// OnConstraint sets the conflict target to the named constraint, completed by
// DoNothing or DoUpdate.
func (query *InsertQuery[T]) OnConstraint(name string) *InsertQuery[T] {
	query.conflictClause().constraint = name
	return query
}

// DoNothing skips rows that conflict. Without OnConflict or OnConstraint it
// skips a conflict on any constraint.
func (query *InsertQuery[T]) DoNothing() *InsertQuery[T] {
	conflict := query.conflictClause()
	conflict.nothing, conflict.update = true, nil
	return query
}

// DoUpdate updates the existing row of a conflict with the assignments and
// conditions configured by build.
func (query *InsertQuery[T]) DoUpdate(build func(*ConflictUpdate)) *InsertQuery[T] {
	update := &ConflictUpdate{}
	if build != nil {
		build(update)
	}
	conflict := query.conflictClause()
	conflict.nothing, conflict.update = false, update
	return query
}

func (query *InsertQuery[T]) conflictClause() *conflictClause {
	if query.conflict == nil {
		query.conflict = &conflictClause{}
	}
	return query.conflict
}

// Returning adds RETURNING props, or every mapped property when props is
// empty, for All and One.
func (query *InsertQuery[T]) Returning(props ...Property) *InsertQuery[T] {
	query.returning.add(props)
	return query
}

// insertColumns returns the inserted columns: the entity columns without the
// omitted ones, then the Set columns that no entity column already names.
func (query *InsertQuery[T]) insertColumns() []Property {
	var columns []Property
	if len(query.entities) > 0 {
		columns = slices.DeleteFunc(slices.Clone(query.repo.properties), func(property Property) bool {
			return slices.Contains(query.omitted, property)
		})
	}
	for _, set := range query.sets {
		if len(query.entities) == 0 || !slices.Contains(columns, set.property) {
			columns = append(columns, set.property)
		}
	}
	return columns
}

func (query *InsertQuery[T]) validate() error {
	properties := slices.Concat(query.omitted, query.conflictCols, query.updateOnConflict, query.returning.referencedProperties())
	for _, set := range query.sets {
		properties = append(properties, set.property)
		properties = append(properties, expressionProperties(set.value)...)
	}
	if query.conflict != nil {
		if len(query.conflictCols) > 0 || len(query.updateOnConflict) > 0 {
			return errors.New("repository: UpdateOnConflict cannot be combined with OnConflict or OnConstraint")
		}
		properties = append(properties, query.conflict.properties()...)
	}
	if slices.Contains(query.entities, nil) {
		return fmt.Errorf("repository: nil entity to insert into table %q", query.repo.table)
	}
	return query.repo.validateProperties(properties)
}

// Build returns the INSERT SQL and its arguments.
func (query *InsertQuery[T]) Build() (string, []any, error) {
	// Checked before the hooks, so that a hook never turns an empty statement
	// into a row of its own values.
	if len(query.entities) == 0 && len(query.sets) == 0 {
		return "", nil, fmt.Errorf("repository: no columns to insert for table %q", query.repo.table)
	}
	hooked, err := query.hooked()
	if err != nil {
		return "", nil, err
	}
	return hooked.build()
}

func (query *InsertQuery[T]) build() (string, []any, error) {
	if err := query.validate(); err != nil {
		return "", nil, err
	}
	columns := query.insertColumns()
	if len(columns) == 0 {
		return "", nil, fmt.Errorf("repository: no columns to insert for table %q", query.repo.table)
	}

	var args []any
	rows := max(len(query.entities), 1)
	values := make([]string, rows)
	for row := range rows {
		placeholders := make([]string, len(columns))
		for index, column := range columns {
			value, err := query.columnValue(row, column)
			if err != nil {
				return "", nil, err
			}
			placeholder, err := bind(value, &args)
			if err != nil {
				return "", nil, err
			}
			placeholders[index] = placeholder
		}
		values[row] = "(" + strings.Join(placeholders, ", ") + ")"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES %s",
		query.repo.table,
		strings.Join(columns, ", "),
		strings.Join(values, ", "),
	)

	if len(query.conflictCols) > 0 && len(query.updateOnConflict) > 0 {
		setClauses := make([]string, len(query.updateOnConflict))
		for i, col := range query.updateOnConflict {
			setClauses[i] = fmt.Sprintf("%s = EXCLUDED.%s", col, col)
		}
		fmt.Fprintf(&sb, " ON CONFLICT (%s) DO UPDATE SET %s",
			strings.Join(query.conflictCols, ", "),
			strings.Join(setClauses, ", "),
		)
	}
	if conflict := query.resolvedConflict(); conflict != nil {
		if err := conflict.write(&sb, &args); err != nil {
			return "", nil, err
		}
	}
	if err := query.returning.write(&sb, query.repo.table, query.repo.properties, false, &args); err != nil {
		return "", nil, err
	}

	return sb.String(), args, nil
}

// columnValue returns the value of column for row: the Set value when one
// names the column, otherwise the entity's field.
func (query *InsertQuery[T]) columnValue(row int, column Property) (any, error) {
	if index := slices.IndexFunc(query.sets, func(set SetClause) bool { return set.property == column }); index >= 0 {
		return query.sets[index].value, nil
	}
	return query.repo.fieldValue(query.entities[row], column)
}

func (query *InsertQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// Execute runs the INSERT query and returns the number of inserted or updated
// rows.
func (query *InsertQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	return execute(ctx, query, tx)
}

// All runs the INSERT query and returns the RETURNING rows, every mapped
// property when Returning was not called. Rows skipped by DoNothing are not
// returned.
func (query *InsertQuery[T]) All(ctx context.Context, tx ...pgx.Tx) ([]*T, error) {
	returning := *query
	returning.returning.require()
	return collectReturning[T](ctx, &returning, returning.returning, tx)
}

// One runs the INSERT query like All and returns its only row. It returns
// ErrNotFound when DoNothing skipped the row.
func (query *InsertQuery[T]) One(ctx context.Context, tx ...pgx.Tx) (*T, error) {
	results, err := query.All(ctx, tx...)
	if err != nil {
		return nil, err
	}
	return only(results)
}

// ── UpdateQuery ───────────────────────────────────────────────────────────────

// UpdateQuery builds UPDATE queries.
type UpdateQuery[T IEntity] struct {
	repo      *Repository[T]
	ctes      []CTEClause
	sets      []SetClause
	from      []fromClause
	wheres    []WhereClause
	returning returningClause
}

// With adds a CTE. Arguments bind as in SelectQuery.With.
func (query *UpdateQuery[T]) With(name, sql string, args ...any) *UpdateQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args})
	return query
}

// WithRecursive adds a recursive CTE. Arguments bind as in SelectQuery.With.
func (query *UpdateQuery[T]) WithRecursive(name, sql string, args ...any) *UpdateQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args, recursive: true})
	return query
}

// Set adds an assignment. The value may be an Expression.
func (query *UpdateQuery[T]) Set(prop Property, value any) *UpdateQuery[T] {
	query.sets = append(query.sets, SetClause{property: prop, value: value})
	return query
}

// Unset removes the assignments of props, so an entity hook can keep a column
// it manages from being updated.
func (query *UpdateQuery[T]) Unset(props ...Property) *UpdateQuery[T] {
	// DeleteFunc works in place: cloning first keeps the query this one was
	// copied from intact, such as the caller's query behind a hook's copy.
	query.sets = slices.DeleteFunc(slices.Clone(query.sets), func(set SetClause) bool {
		return slices.Contains(props, set.property)
	})
	return query
}

// From adds a table to UPDATE … FROM, whose columns the assignments and
// conditions can reference as qualified properties.
func (query *UpdateQuery[T]) From(table string, alias ...string) *UpdateQuery[T] {
	from := fromClause{table: table}
	if len(alias) > 0 {
		from.alias = alias[0]
	}
	query.from = append(query.from, from)
	return query
}

// Returning adds RETURNING props, or every mapped property when props is
// empty, for All and One.
func (query *UpdateQuery[T]) Returning(props ...Property) *UpdateQuery[T] {
	query.returning.add(props)
	return query
}

// Where adds an AND condition. A value may be an Expression.
func (query *UpdateQuery[T]) Where(prop Property, op Operator, values ...any) *UpdateQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values})
	return query
}

// OrWhere adds an OR condition. A value may be an Expression.
func (query *UpdateQuery[T]) OrWhere(prop Property, op Operator, values ...any) *UpdateQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values, or: true})
	return query
}

// WhereExpression adds expression as an AND condition.
func (query *UpdateQuery[T]) WhereExpression(expression Expression) *UpdateQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, false))
	return query
}

// OrWhereExpression adds expression as an OR condition.
func (query *UpdateQuery[T]) OrWhereExpression(expression Expression) *UpdateQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, true))
	return query
}

// WhereGroup adds the conditions built by build, in parentheses, as an AND
// condition.
func (query *UpdateQuery[T]) WhereGroup(build func(*Conditions)) *UpdateQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, false))
	return query
}

// OrWhereGroup adds the conditions built by build, in parentheses, as an OR
// condition.
func (query *UpdateQuery[T]) OrWhereGroup(build func(*Conditions)) *UpdateQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, true))
	return query
}

// Build returns the UPDATE SQL and its arguments.
func (query *UpdateQuery[T]) Build() (string, []any, error) {
	// Checked before the hooks, so that a hook never turns an UPDATE without
	// assignments into one that writes only its own.
	if len(query.sets) == 0 {
		return "", nil, fmt.Errorf("repository: no SET clauses for UPDATE on table %q", query.repo.table)
	}
	hooked, err := query.hooked()
	if err != nil {
		return "", nil, err
	}
	return hooked.build()
}

func (query *UpdateQuery[T]) build() (string, []any, error) {
	if len(query.sets) == 0 {
		return "", nil, fmt.Errorf("repository: no SET clauses for UPDATE on table %q", query.repo.table)
	}

	setProps := make([]Property, len(query.sets))
	setValues := make([]any, len(query.sets))
	for i, s := range query.sets {
		setProps[i] = s.property
		setValues[i] = s.value
	}
	if err := query.repo.validateProperties(setProps); err != nil {
		return "", nil, err
	}
	if err := query.repo.validateProperties(expressionProperties(setValues...)); err != nil {
		return "", nil, err
	}
	if err := query.repo.validateProperties(whereProperties(query.wheres)); err != nil {
		return "", nil, err
	}
	if err := query.repo.validateProperties(query.returning.referencedProperties()); err != nil {
		return "", nil, err
	}
	for _, from := range query.from {
		if err := from.validate(); err != nil {
			return "", nil, err
		}
	}

	var args []any
	var sb strings.Builder
	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return "", nil, err
	}

	setClauses := make([]string, 0, len(query.sets))
	for _, s := range query.sets {
		placeholder, err := bind(s.value, &args)
		if err != nil {
			return "", nil, err
		}
		setClauses = append(setClauses, s.property+" = "+placeholder)
	}
	fmt.Fprintf(&sb, "UPDATE %s SET %s", query.repo.table, strings.Join(setClauses, ", "))
	if len(query.from) > 0 {
		tables := make([]string, len(query.from))
		for index, from := range query.from {
			tables[index] = from.String()
		}
		fmt.Fprintf(&sb, " FROM %s", strings.Join(tables, ", "))
	}

	if clause, err := buildWhereSQL(query.wheres, &args); err != nil {
		return "", nil, err
	} else if clause != "" {
		fmt.Fprintf(&sb, " %s", clause)
	}
	if err := query.returning.write(&sb, query.repo.table, query.repo.properties, len(query.from) > 0, &args); err != nil {
		return "", nil, err
	}

	return sb.String(), args, nil
}

func (query *UpdateQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// Execute runs the UPDATE query and returns the number of updated rows.
func (query *UpdateQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	return execute(ctx, query, tx)
}

// All runs the UPDATE query and returns the updated rows, every mapped
// property when Returning was not called.
func (query *UpdateQuery[T]) All(ctx context.Context, tx ...pgx.Tx) ([]*T, error) {
	returning := *query
	returning.returning.require()
	return collectReturning[T](ctx, &returning, returning.returning, tx)
}

// One runs the UPDATE query like All and returns its only row: ErrNotFound
// when no row was updated and ErrMultipleRows when more than one was.
func (query *UpdateQuery[T]) One(ctx context.Context, tx ...pgx.Tx) (*T, error) {
	results, err := query.All(ctx, tx...)
	if err != nil {
		return nil, err
	}
	return only(results)
}

// ── DeleteQuery ───────────────────────────────────────────────────────────────

// DeleteQuery builds DELETE queries.
type DeleteQuery[T IEntity] struct {
	repo      *Repository[T]
	ctes      []CTEClause
	wheres    []WhereClause
	returning returningClause
}

// With adds a CTE. Arguments bind as in SelectQuery.With.
func (query *DeleteQuery[T]) With(name, sql string, args ...any) *DeleteQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args})
	return query
}

// WithRecursive adds a recursive CTE. Arguments bind as in SelectQuery.With.
func (query *DeleteQuery[T]) WithRecursive(name, sql string, args ...any) *DeleteQuery[T] {
	query.ctes = append(query.ctes, CTEClause{name: name, query: sql, args: args, recursive: true})
	return query
}

// Where adds an AND condition. A value may be an Expression.
func (query *DeleteQuery[T]) Where(prop Property, op Operator, values ...any) *DeleteQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values})
	return query
}

// OrWhere adds an OR condition. A value may be an Expression.
func (query *DeleteQuery[T]) OrWhere(prop Property, op Operator, values ...any) *DeleteQuery[T] {
	query.wheres = append(query.wheres, WhereClause{property: prop, op: op, values: values, or: true})
	return query
}

// WhereExpression adds expression as an AND condition.
func (query *DeleteQuery[T]) WhereExpression(expression Expression) *DeleteQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, false))
	return query
}

// OrWhereExpression adds expression as an OR condition.
func (query *DeleteQuery[T]) OrWhereExpression(expression Expression) *DeleteQuery[T] {
	query.wheres = append(query.wheres, expressionClause(expression, true))
	return query
}

// WhereGroup adds the conditions built by build, in parentheses, as an AND
// condition.
func (query *DeleteQuery[T]) WhereGroup(build func(*Conditions)) *DeleteQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, false))
	return query
}

// OrWhereGroup adds the conditions built by build, in parentheses, as an OR
// condition.
func (query *DeleteQuery[T]) OrWhereGroup(build func(*Conditions)) *DeleteQuery[T] {
	query.wheres = append(query.wheres, groupClause(build, true))
	return query
}

// Returning adds RETURNING props, or every mapped property when props is
// empty, for All and One.
func (query *DeleteQuery[T]) Returning(props ...Property) *DeleteQuery[T] {
	query.returning.add(props)
	return query
}

// Build returns the DELETE SQL and its arguments.
func (query *DeleteQuery[T]) Build() (string, []any, error) {
	hooked, err := query.hooked()
	if err != nil {
		return "", nil, err
	}
	return hooked.build()
}

func (query *DeleteQuery[T]) build() (string, []any, error) {
	var args []any
	var sb strings.Builder
	if err := query.repo.validateProperties(whereProperties(query.wheres)); err != nil {
		return "", nil, err
	}
	if err := query.repo.validateProperties(query.returning.referencedProperties()); err != nil {
		return "", nil, err
	}
	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return "", nil, err
	}
	fmt.Fprintf(&sb, "DELETE FROM %s", query.repo.table)

	if clause, err := buildWhereSQL(query.wheres, &args); err != nil {
		return "", nil, err
	} else if clause != "" {
		fmt.Fprintf(&sb, " %s", clause)
	}
	if err := query.returning.write(&sb, query.repo.table, query.repo.properties, false, &args); err != nil {
		return "", nil, err
	}

	return sb.String(), args, nil
}

func (query *DeleteQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// Execute runs the DELETE query and returns the number of deleted rows.
func (query *DeleteQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	return execute(ctx, query, tx)
}

// All runs the DELETE query and returns the deleted rows, every mapped
// property when Returning was not called.
func (query *DeleteQuery[T]) All(ctx context.Context, tx ...pgx.Tx) ([]*T, error) {
	returning := *query
	returning.returning.require()
	return collectReturning[T](ctx, &returning, returning.returning, tx)
}

// One runs the DELETE query like All and returns its only row: ErrNotFound
// when no row was deleted and ErrMultipleRows when more than one was.
func (query *DeleteQuery[T]) One(ctx context.Context, tx ...pgx.Tx) (*T, error) {
	results, err := query.All(ctx, tx...)
	if err != nil {
		return nil, err
	}
	return only(results)
}

// ── SQL helpers ───────────────────────────────────────────────────────────────

// execute runs a statement that returns no rows and reports the rows affected.
func execute(ctx context.Context, statement Statement, tx []pgx.Tx) (int64, error) {
	var affected int64
	err := withStatements(ctx, statement, tx, func(session session, built builtStatement) error {
		tag, err := session.exec(ctx, built.sql, built.args...)
		if err == nil {
			affected += tag.RowsAffected()
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// writeCTESQL writes the WITH clause followed by a space, when there are CTEs.
func writeCTESQL(sb *strings.Builder, ctes []CTEClause, args *[]any) error {
	cte, err := buildCTESQL(ctes, args)
	if err != nil {
		return err
	}
	if cte != "" {
		sb.WriteString(cte)
		sb.WriteByte(' ')
	}
	return nil
}

// buildCTESQL builds WITH SQL. A CTE with arguments binds them to its "?"
// placeholders; one without is written verbatim.
func buildCTESQL(ctes []CTEClause, args *[]any) (string, error) {
	if len(ctes) == 0 {
		return "", nil
	}
	recursive := false
	parts := make([]string, len(ctes))
	for i, c := range ctes {
		recursive = recursive || c.recursive
		query := c.query
		if len(c.args) > 0 {
			rendered, err := Raw(c.query, c.args...).render(args)
			if err != nil {
				return "", err
			}
			query = rendered
		}
		parts[i] = c.name + " AS (" + query + ")"
	}
	keyword := "WITH "
	if recursive {
		keyword = "WITH RECURSIVE "
	}
	return keyword + strings.Join(parts, ", "), nil
}

// Expressions selects only ColumnExpression entries, for aggregates collected
// into a separate result type. Columns and Omit do not affect this projection.
func (query *SelectQuery[T]) Expressions() *SelectQuery[T] {
	query.onlyExpressions = true
	return query
}

// OrderByExpression appends a trusted expression as an ordering key.
func (query *SelectQuery[T]) OrderByExpression(expression Expression, sort SortOption) *SelectQuery[T] {
	query.orders = append(query.orders, orderClause{expression: &expression, sort: sort})
	return query
}

// Where sets the predicate of the ON CONFLICT index inference target.
func (query *InsertQuery[T]) Where(predicate Expression) *InsertQuery[T] {
	query.conflictClause().predicate = &predicate
	return query
}

// ReturningExpression returns an expression under alias. With no Returning
// columns, only the expressions are returned. Read them with Collect/CollectOne.
func (query *InsertQuery[T]) ReturningExpression(alias string, expression Expression) *InsertQuery[T] {
	query.returning.enabled = true
	query.returning.expressions = append(query.returning.expressions, columnExpression{alias: alias, expression: expression})
	return query
}

// ReturningExpression returns an expression under alias, readable with Collect.
func (query *UpdateQuery[T]) ReturningExpression(alias string, expression Expression) *UpdateQuery[T] {
	query.returning.enabled = true
	query.returning.expressions = append(query.returning.expressions, columnExpression{alias: alias, expression: expression})
	return query
}

// ReturningExpression returns an expression under alias, readable with Collect.
func (query *DeleteQuery[T]) ReturningExpression(alias string, expression Expression) *DeleteQuery[T] {
	query.returning.enabled = true
	query.returning.expressions = append(query.returning.expressions, columnExpression{alias: alias, expression: expression})
	return query
}
