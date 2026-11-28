package repository

import (
	"context"
	"fmt"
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
type SelectQuery[T any] struct {
	repo    *Repository[T]
	ctes    []CTEClause
	joins   []JoinClause
	wheres  []WhereClause
	orderBy Property
	sortOpt SortOption
	limit   uint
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

// Join adds an INNER JOIN.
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

// OrderBy sets ORDER BY.
func (query *SelectQuery[T]) OrderBy(prop Property, sort SortOption) *SelectQuery[T] {
	query.orderBy = prop
	query.sortOpt = sort
	return query
}

// Limit sets LIMIT.
func (query *SelectQuery[T]) Limit(n uint) *SelectQuery[T] {
	query.limit = n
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

// buildSelectSQL builds SELECT SQL.
func (query *SelectQuery[T]) buildSelectSQL(limit uint) (string, []any, error) {
	var args []any
	var sb strings.Builder

	if err := query.validate(); err != nil {
		return "", nil, err
	}

	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return "", nil, err
	}

	cols := query.repo.properties
	if len(query.joins) > 0 {
		qualified := make([]string, len(cols))
		for i, c := range cols {
			qualified[i] = query.repo.table + "." + c
		}
		cols = qualified
	}
	fmt.Fprintf(&sb, "SELECT %s", strings.Join(cols, ", "))
	if err := query.buildFrom(&sb, &args); err != nil {
		return "", nil, err
	}

	if query.orderBy != "" {
		fmt.Fprintf(&sb, " ORDER BY %s %s", query.orderBy, query.sortOpt)
	}
	if limit > 0 {
		fmt.Fprintf(&sb, " LIMIT %d", limit)
	}

	return sb.String(), args, nil
}

func (query *SelectQuery[T]) validate() error {
	if query.orderBy != "" {
		if err := query.repo.validateProperties([]Property{query.orderBy}); err != nil {
			return err
		}
	}
	return query.repo.validateProperties(whereProperties(query.wheres))
}

// Build returns the SELECT SQL and its arguments.
func (query *SelectQuery[T]) Build() (string, []any, error) {
	return query.buildSelectSQL(query.limit)
}

func (query *SelectQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// collect runs a SELECT built with limit and scans every row into T.
func (query *SelectQuery[T]) collect(ctx context.Context, limit uint, tx []pgx.Tx) ([]*T, error) {
	sql, args, err := query.buildSelectSQL(limit)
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
	return pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[T])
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

// Exists reports whether any row matches.
func (query *SelectQuery[T]) Exists(ctx context.Context, tx ...pgx.Tx) (bool, error) {
	var args []any
	var sb strings.Builder

	if err := query.validate(); err != nil {
		return false, err
	}

	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return false, err
	}
	sb.WriteString("SELECT EXISTS(SELECT 1")
	if err := query.buildFrom(&sb, &args); err != nil {
		return false, err
	}
	sb.WriteString(")")

	var exists bool
	if err := query.scanRow(ctx, tx, sb.String(), args, &exists); err != nil {
		return false, err
	}
	return exists, nil
}

// Count returns the number of matching rows.
func (query *SelectQuery[T]) Count(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	var args []any
	var sb strings.Builder

	if err := query.validate(); err != nil {
		return 0, err
	}

	if err := writeCTESQL(&sb, query.ctes, &args); err != nil {
		return 0, err
	}
	sb.WriteString("SELECT COUNT(*)")
	if err := query.buildFrom(&sb, &args); err != nil {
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

// InsertQuery builds INSERT queries.
type InsertQuery[T any] struct {
	repo             *Repository[T]
	sets             []SetClause
	conflictCols     []Property
	updateOnConflict []Property
}

// Set adds a column value. The value may be an Expression.
func (query *InsertQuery[T]) Set(prop Property, value any) *InsertQuery[T] {
	query.sets = append(query.sets, SetClause{property: prop, value: value})
	return query
}

// UpdateOnConflict adds an upsert clause.
func (query *InsertQuery[T]) UpdateOnConflict(conflictCols []Property, updateCols ...Property) *InsertQuery[T] {
	query.conflictCols = conflictCols
	query.updateOnConflict = updateCols
	return query
}

// Build returns the INSERT SQL and its arguments.
func (query *InsertQuery[T]) Build() (string, []any, error) {
	if len(query.sets) == 0 {
		return "", nil, fmt.Errorf("repository: no columns to insert for table %q", query.repo.table)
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
	if err := query.repo.validateProperties(query.conflictCols); err != nil {
		return "", nil, err
	}
	if err := query.repo.validateProperties(query.updateOnConflict); err != nil {
		return "", nil, err
	}

	var args []any
	cols := make([]string, len(query.sets))
	placeholders := make([]string, len(query.sets))
	for i, s := range query.sets {
		cols[i] = s.property
		placeholder, err := bind(s.value, &args)
		if err != nil {
			return "", nil, err
		}
		placeholders[i] = placeholder
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "INSERT INTO %s (%s) VALUES (%s)",
		query.repo.table,
		strings.Join(cols, ", "),
		strings.Join(placeholders, ", "),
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

	return sb.String(), args, nil
}

func (query *InsertQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// Execute runs the INSERT query and returns the number of inserted or updated
// rows.
func (query *InsertQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	return execute(ctx, query, tx)
}

// ── UpdateQuery ───────────────────────────────────────────────────────────────

// UpdateQuery builds UPDATE queries.
type UpdateQuery[T any] struct {
	repo   *Repository[T]
	ctes   []CTEClause
	sets   []SetClause
	wheres []WhereClause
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

// Build returns the UPDATE SQL and its arguments.
func (query *UpdateQuery[T]) Build() (string, []any, error) {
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

	if clause, err := buildWhereSQL(query.wheres, &args); err != nil {
		return "", nil, err
	} else if clause != "" {
		fmt.Fprintf(&sb, " %s", clause)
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

// ── DeleteQuery ───────────────────────────────────────────────────────────────

// DeleteQuery builds DELETE queries.
type DeleteQuery[T any] struct {
	repo   *Repository[T]
	ctes   []CTEClause
	wheres []WhereClause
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

// Build returns the DELETE SQL and its arguments.
func (query *DeleteQuery[T]) Build() (string, []any, error) {
	var args []any
	var sb strings.Builder
	if err := query.repo.validateProperties(whereProperties(query.wheres)); err != nil {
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

	return sb.String(), args, nil
}

func (query *DeleteQuery[T]) dataSource() *pgxext.DataSource {
	return query.repo.DataSource
}

// Execute runs the DELETE query and returns the number of deleted rows.
func (query *DeleteQuery[T]) Execute(ctx context.Context, tx ...pgx.Tx) (int64, error) {
	return execute(ctx, query, tx)
}

// ── SQL helpers ───────────────────────────────────────────────────────────────

// execute runs a statement that returns no rows and reports the rows affected.
func execute(ctx context.Context, statement Statement, tx []pgx.Tx) (int64, error) {
	sql, args, err := statement.Build()
	if err != nil {
		return 0, err
	}
	session, err := newSession(statement.dataSource(), tx)
	if err != nil {
		return 0, err
	}
	tag, err := session.exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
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

// buildWhereSQL builds WHERE SQL.
func buildWhereSQL(wheres []WhereClause, args *[]any) (string, error) {
	if len(wheres) == 0 {
		return "", nil
	}

	// Split into AND-separated groups; each group holds one or more clauses
	// joined by OR (a new group starts whenever or==false).
	type group []WhereClause
	var groups []group
	for _, w := range wheres {
		if !w.or || len(groups) == 0 {
			groups = append(groups, group{w})
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], w)
		}
	}

	andParts := make([]string, len(groups))
	for i, g := range groups {
		if len(g) == 1 {
			sql, err := whereClauseSQL(g[0], args)
			if err != nil {
				return "", err
			}
			andParts[i] = sql
		} else {
			orParts := make([]string, len(g))
			for j, w := range g {
				sql, err := whereClauseSQL(w, args)
				if err != nil {
					return "", err
				}
				orParts[j] = sql
			}
			andParts[i] = "(" + strings.Join(orParts, " OR ") + ")"
		}
	}
	return "WHERE " + strings.Join(andParts, " AND "), nil
}

// whereClauseSQL builds one WHERE clause.
func whereClauseSQL(w WhereClause, args *[]any) (string, error) {
	switch w.op {
	case IsNull, IsNotNull:
		return w.property + " " + w.op.String(), nil

	case In, NotIn:
		if len(w.values) == 0 {
			if w.op == In {
				return "FALSE", nil
			}
			return "TRUE", nil
		}
		ph := make([]string, len(w.values))
		for i, v := range w.values {
			placeholder, err := bind(v, args)
			if err != nil {
				return "", err
			}
			ph[i] = placeholder
		}
		return fmt.Sprintf("%s %s (%s)", w.property, w.op, strings.Join(ph, ", ")), nil

	default:
		if len(w.values) == 0 {
			return "", fmt.Errorf("repository: missing value for WHERE %q %s", w.property, w.op)
		}
		placeholder, err := bind(w.values[0], args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s %s", w.property, w.op, placeholder), nil
	}
}

func whereProperties(wheres []WhereClause) []Property {
	props := make([]Property, 0, len(wheres))
	for _, w := range wheres {
		props = append(props, w.property)
		props = append(props, expressionProperties(w.values...)...)
	}
	return props
}
