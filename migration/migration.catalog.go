package migration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// liveColumn is a column as the catalog describes it, normalized by
// PostgreSQL: format_type for the type and pg_get_expr for the default.
type liveColumn struct {
	name       string
	sqlType    string
	notNull    bool
	defaultSQL string
	identity   bool
}

// liveConstraint is a constraint as pg_get_constraintdef renders it, with
// the columns it covers and, for a foreign key, the referenced table and
// columns.
type liveConstraint struct {
	name       string
	kind       string
	definition string
	columns    []string
	// table owns the constraint, as regclass renders it.
	table      string
	target     string
	referenced []string
	// index is the index a primary key or unique constraint owns, or the
	// one a foreign key depends on.
	index int64
}

// constraintColumns selects a constraint's covered and referenced column
// names; the query aliases pg_constraint as c.
const constraintColumns = `c.conname, c.contype::text, pg_get_constraintdef(c.oid),
       ARRAY(SELECT a.attname::text FROM unnest(c.conkey) AS key(attnum)
             JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = key.attnum),
       c.conrelid::regclass::text,
       CASE WHEN c.confrelid = 0 THEN '' ELSE c.confrelid::regclass::text END,
       ARRAY(SELECT a.attname::text FROM unnest(c.confkey) AS key(attnum)
             JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = key.attnum),
       c.conindid::bigint`

func scanConstraint(row pgx.CollectableRow) (liveConstraint, error) {
	var constraint liveConstraint
	err := row.Scan(&constraint.name, &constraint.kind, &constraint.definition, &constraint.columns,
		&constraint.table, &constraint.target, &constraint.referenced, &constraint.index)
	return constraint, err
}

func schemaExists(ctx context.Context, tx pgx.Tx, schema string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists)
	return exists, err
}

func tableExists(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists)
	return exists, err
}

// readColumns returns the table's columns in their order.
func readColumns(ctx context.Context, tx pgx.Tx, name string) ([]liveColumn, error) {
	rows, err := tx.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
       COALESCE(pg_get_expr(d.adbin, d.adrelid), ''), a.attidentity <> ''
FROM pg_attribute a
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = $1::regclass AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (liveColumn, error) {
		var column liveColumn
		err := row.Scan(&column.name, &column.sqlType, &column.notNull, &column.defaultSQL, &column.identity)
		return column, err
	})
}

// readConstraints returns the table's primary key, unique, check and foreign
// key constraints. NOT NULL constraints (contype n, PostgreSQL 18) are the
// columns' nullability, synchronized with the columns.
func readConstraints(ctx context.Context, tx pgx.Tx, name string) ([]liveConstraint, error) {
	rows, err := tx.Query(ctx, `SELECT `+constraintColumns+`
FROM pg_constraint c
WHERE c.conrelid = $1::regclass AND c.contype IN ('p', 'u', 'c', 'f')
ORDER BY c.conname`, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanConstraint)
}

// readReferencingKeys returns the foreign keys of other tables that reference
// the table.
func readReferencingKeys(ctx context.Context, tx pgx.Tx, name string) ([]liveConstraint, error) {
	rows, err := tx.Query(ctx, `SELECT `+constraintColumns+`
FROM pg_constraint c
WHERE c.confrelid = $1::regclass AND c.conrelid <> c.confrelid AND c.contype = 'f'
ORDER BY c.conrelid::regclass::text, c.conname`, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanConstraint)
}

// readEnum returns the labels of the enum type name in order, and whether the
// type exists. A type of that name that is not an enum is ErrEnumConflict.
func readEnum(ctx context.Context, tx pgx.Tx, name string) ([]string, bool, error) {
	var kind string
	var labels []string
	err := tx.QueryRow(ctx, `SELECT t.typtype::text,
       COALESCE(array_agg(e.enumlabel ORDER BY e.enumsortorder) FILTER (WHERE e.enumlabel IS NOT NULL), '{}')
FROM pg_type t
LEFT JOIN pg_enum e ON e.enumtypid = t.oid
WHERE t.oid = to_regtype($1)
GROUP BY t.typtype`, name).Scan(&kind, &labels)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case kind != "e":
		return nil, false, fmt.Errorf("%w: %s exists and is not an enum", ErrEnumConflict, name)
	}
	return labels, true, nil
}

// typeInUse reports whether any column, of any table, has the type name or
// an array of it.
func typeInUse(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	var used bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
    SELECT 1 FROM pg_type t
    JOIN pg_attribute a ON a.atttypid IN (t.oid, t.typarray) AND NOT a.attisdropped
    WHERE t.oid = to_regtype($1))`, name).Scan(&used)
	return used, err
}

// relationName returns name as regclass and pg_get_constraintdef render it,
// qualified only when the search_path does not resolve it, and whether the
// relation exists.
func relationName(ctx context.Context, tx pgx.Tx, name string) (string, bool, error) {
	var rendered *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1)::text`, name).Scan(&rendered); err != nil {
		return "", false, err
	}
	if rendered == nil {
		return "", false, nil
	}
	return *rendered, true, nil
}

// readKeywords returns the server's keywords that quote_ident quotes: every
// category but unreserved.
func readKeywords(ctx context.Context, tx pgx.Tx) (map[string]struct{}, error) {
	rows, err := tx.Query(ctx, `SELECT word FROM pg_get_keywords() WHERE catcode <> 'U'`)
	if err != nil {
		return nil, err
	}
	words, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	keywords := make(map[string]struct{}, len(words))
	for _, word := range words {
		keywords[word] = struct{}{}
	}
	return keywords, nil
}

// renderType returns the type name as format_type renders it, and whether
// the type exists.
func renderType(ctx context.Context, tx pgx.Tx, name string) (string, bool, error) {
	var rendered *string
	if err := tx.QueryRow(ctx, `SELECT to_regtype($1)::text`, name).Scan(&rendered); err != nil {
		return "", false, err
	}
	if rendered == nil {
		return "", false, nil
	}
	return *rendered, true, nil
}

// typeUser is a column whose type is a given type or an array of it.
type typeUser struct {
	table  string
	column string
}

// readTypeUsers returns the columns, of any relation, whose type is name or
// an array of it.
func readTypeUsers(ctx context.Context, tx pgx.Tx, name string) ([]typeUser, error) {
	rows, err := tx.Query(ctx, `SELECT a.attrelid::regclass::text, a.attname::text
FROM pg_type t
JOIN pg_attribute a ON a.atttypid IN (t.oid, t.typarray) AND a.attnum > 0 AND NOT a.attisdropped
WHERE t.oid = to_regtype($1)
ORDER BY 1, 2`, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (typeUser, error) {
		var user typeUser
		err := row.Scan(&user.table, &user.column)
		return user, err
	})
}
