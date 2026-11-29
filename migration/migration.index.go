package migration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// IndexBuilder builds a TableIndex. Build separates fluent methods from the
// descriptor's fields with the same names.
type IndexBuilder struct{ index TableIndex }

// KeyBuilder builds an ordered index key.
type KeyBuilder struct{ key IndexKey }

// Key names a column key.
func Key(column string) KeyBuilder { return KeyBuilder{key: IndexKey{Column: column}} }

// Expression declares trusted SQL evaluated for each indexed row.
func Expression(sql string) KeyBuilder { return KeyBuilder{key: IndexKey{Expression: sql}} }

func (builder KeyBuilder) Desc() KeyBuilder       { builder.key.Descending = true; return builder }
func (builder KeyBuilder) NullsFirst() KeyBuilder { builder.key.Nulls = NullsFirst; return builder }
func (builder KeyBuilder) NullsLast() KeyBuilder  { builder.key.Nulls = NullsLast; return builder }
func (builder KeyBuilder) Ops(opclass string) KeyBuilder {
	builder.key.OpClass = opclass
	return builder
}
func (builder KeyBuilder) Collate(collation string) KeyBuilder {
	builder.key.Collation = collation
	return builder
}

// Index builds a secondary index from column strings, IndexKeys or KeyBuilders.
// Invalid key values are rejected when the entity is mapped, before I/O.
func Index(keys ...any) IndexBuilder {
	index := TableIndex{}
	for _, key := range keys {
		switch key := key.(type) {
		case string:
			index.Keys = append(index.Keys, IndexKey{Column: key})
		case IndexKey:
			index.Keys = append(index.Keys, key)
		case KeyBuilder:
			index.Keys = append(index.Keys, key.key)
		default:
			index.Keys = append(index.Keys, IndexKey{})
		}
	}
	return IndexBuilder{index: index}
}

// UniqueIndex builds a unique secondary index.
func UniqueIndex(keys ...any) IndexBuilder {
	builder := Index(keys...)
	builder.index.Unique = true
	return builder
}

func (builder IndexBuilder) Using(method IndexMethod) IndexBuilder {
	builder.index.Method = method
	return builder
}
func (builder IndexBuilder) Where(sql string) IndexBuilder { builder.index.Where = sql; return builder }
func (builder IndexBuilder) Include(columns ...string) IndexBuilder {
	builder.index.Include = slices.Concat(builder.index.Include, columns)
	return builder
}
func (builder IndexBuilder) NullsNotDistinct() IndexBuilder {
	builder.index.NullsNotDistinct = true
	return builder
}
func (builder IndexBuilder) Named(name string) IndexBuilder {
	builder.index.Name = name
	return builder
}
func (builder IndexBuilder) With(key, value string) IndexBuilder {
	builder.index.With = maps.Clone(builder.index.With)
	if builder.index.With == nil {
		builder.index.With = map[string]string{}
	}
	builder.index.With[key] = value
	return builder
}

// Build returns a descriptor with independent key, include and parameter storage.
func (builder IndexBuilder) Build() TableIndex {
	index := builder.index
	index.Keys = slices.Clone(index.Keys)
	index.Include = slices.Clone(index.Include)
	index.With = maps.Clone(index.With)
	return index
}

func indexName(table string, index TableIndex) string {
	if index.Name != "" {
		return index.Name
	}
	keys := make([]string, len(index.Keys))
	for position, key := range index.Keys {
		keys[position] = key.Column
		if key.Expression != "" {
			digest := sha256.Sum256([]byte(key.Expression))
			keys[position] = fmt.Sprintf("expr_%x", digest[:4])
		}
	}
	suffix := "_idx"
	if index.Unique {
		suffix = "_key"
	}
	return derivedName(table + "_" + strings.Join(keys, "_") + suffix)
}

func (model tableModel) validateIndexes() error {
	seen := map[string]struct{}{}
	for _, constraint := range model.constraints(namer{}) {
		seen[constraint.name] = struct{}{}
	}
	for _, index := range model.indexes {
		name := indexName(model.table, index)
		if !identifierPattern.MatchString(name) || len(name) > maxIdentifier || len(index.Keys) == 0 {
			return fmt.Errorf("%w: invalid index %q", ErrInvalidEntity, name)
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("%w: duplicate index or constraint %q", ErrInvalidEntity, name)
		}
		seen[name] = struct{}{}
		if !slices.Contains([]IndexMethod{"", BTree, HashIndex, GIN, GiST, BRIN, SPGiST}, index.Method) || index.NullsNotDistinct && !index.Unique {
			return fmt.Errorf("%w: invalid index options for %q", ErrInvalidEntity, name)
		}
		columnExists := func(name string) bool {
			return slices.ContainsFunc(model.columns, func(column columnModel) bool { return column.name == name })
		}
		for _, key := range index.Keys {
			if (key.Column == "") == (key.Expression == "") || key.Column != "" && !columnExists(key.Column) || !slices.Contains([]NullsOrder{"", NullsFirst, NullsLast}, key.Nulls) {
				return fmt.Errorf("%w: invalid key of index %q", ErrInvalidEntity, name)
			}
			for _, path := range []string{key.OpClass, key.Collation} {
				if path != "" && !indexPathPattern.MatchString(path) {
					return fmt.Errorf("%w: invalid index identifier %q", ErrInvalidEntity, path)
				}
			}
		}
		for _, column := range index.Include {
			if !columnExists(column) {
				return fmt.Errorf("%w: unknown included column %q", ErrInvalidEntity, column)
			}
		}
		for key := range index.With {
			if !identifierPattern.MatchString(key) {
				return fmt.Errorf("%w: invalid storage parameter %q", ErrInvalidEntity, key)
			}
		}
	}
	return nil
}

func (sync *synchronizer) indexSQL(model tableModel, index TableIndex, name string) string {
	unique := ""
	if index.Unique {
		unique = "UNIQUE "
	}
	method := index.Method
	if method == "" {
		method = BTree
	}
	keys := make([]string, len(index.Keys))
	for position, key := range index.Keys {
		sql := sync.names.quote(key.Column)
		if key.Expression != "" {
			sql = "(" + key.Expression + ")"
		}
		if key.Collation != "" {
			sql += " COLLATE " + sync.names.path(key.Collation)
		}
		if key.OpClass != "" {
			sql += " " + sync.names.path(key.OpClass)
		}
		if key.Descending {
			sql += " DESC"
		}
		if key.Nulls != "" {
			sql += " NULLS " + string(key.Nulls)
		}
		keys[position] = sql
	}
	statement := "CREATE " + unique + "INDEX " + sync.names.quote(name) + " ON " + model.sqlName(sync.names) + " USING " + string(method) + " (" + strings.Join(keys, ", ") + ")"
	if len(index.Include) > 0 {
		statement += " INCLUDE (" + sync.names.list(index.Include) + ")"
	}
	if index.NullsNotDistinct {
		statement += " NULLS NOT DISTINCT"
	}
	if len(index.With) > 0 {
		var parameters []string
		for _, key := range slices.Sorted(maps.Keys(index.With)) {
			parameters = append(parameters, sync.names.quote(key)+" = "+quoteLiteral(index.With[key]))
		}
		statement += " WITH (" + strings.Join(parameters, ", ") + ")"
	}
	if index.Where != "" {
		statement += " WHERE " + index.Where
	}
	return statement
}

var indexPathPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)?$`)

type liveIndex struct {
	name, schema, definition, comment string
	oid                               int64
}

func (sync *synchronizer) readIndexes(ctx context.Context, table string) ([]liveIndex, error) {
	rows, err := sync.tx.Query(ctx, `SELECT c.relname, n.nspname, pg_get_indexdef(c.oid), COALESCE(obj_description(c.oid, 'pg_class'), ''), c.oid::bigint
FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE i.indrelid = $1::regclass AND NOT EXISTS
(SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid AND k.contype IN ('p', 'u', 'x')) ORDER BY c.relname`, table)
	if err != nil {
		return nil, err
	}
	live, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liveIndex, error) {
		var index liveIndex
		err := row.Scan(&index.name, &index.schema, &index.definition, &index.comment, &index.oid)
		return index, err
	})
	if err != nil {
		return nil, err
	}
	return live, nil
}

func (sync *synchronizer) indexes(ctx context.Context, model tableModel) error {
	live, err := sync.readIndexes(ctx, model.sqlName(sync.names))
	if err != nil {
		return err
	}
	for _, current := range live {
		if !slices.ContainsFunc(model.indexes, func(index TableIndex) bool { return indexName(model.table, index) == current.name }) {
			if err := sync.apply(ctx, "DROP INDEX "+sync.names.qualified(current.schema, current.name)); err != nil {
				return err
			}
		}
	}
	for _, index := range model.indexes {
		name := indexName(model.table, index)
		statement := sync.indexSQL(model, index, name)
		digest := fmt.Sprintf("pgxext:%x", sha256.Sum256([]byte(statement)))
		position := slices.IndexFunc(live, func(current liveIndex) bool { return current.name == name })
		schema := model.schema
		if position >= 0 {
			current := live[position]
			schema = current.schema
			if current.comment == digest {
				continue
			}
			if !strings.HasPrefix(current.comment, "pgxext:") {
				equal, err := sync.adoptableIndex(ctx, model, index, current)
				if err != nil {
					return err
				}
				if equal {
					if err := sync.apply(ctx, "COMMENT ON INDEX "+sync.names.qualified(schema, name)+" IS "+quoteLiteral(digest)); err != nil {
						return err
					}
					continue
				}
			}
			if err := sync.apply(ctx, "DROP INDEX "+sync.names.qualified(schema, name)); err != nil {
				return err
			}
		}
		if err := sync.apply(ctx, statement); err != nil {
			return err
		}
		if err := sync.apply(ctx, "COMMENT ON INDEX "+sync.names.qualified(schema, name)+" IS "+quoteLiteral(digest)); err != nil {
			return err
		}
	}
	return nil
}

func (sync *synchronizer) adoptableIndex(
	ctx context.Context,
	model tableModel,
	index TableIndex,
	current liveIndex,
) (bool, error) {
	// A random temporary name also avoids collisions with user-created indexes.
	temporary := "pgxext_probe_" + strings.ToLower(rand.Text())
	if _, err := sync.tx.Exec(ctx, "SAVEPOINT pgxext_index"); err != nil {
		return false, err
	}
	if _, err := sync.tx.Exec(ctx, sync.indexSQL(model, index, temporary)); err != nil {
		return false, err
	}
	var definition string
	if err := sync.tx.QueryRow(ctx, `SELECT pg_get_indexdef($1::regclass)`, sync.names.qualified(current.schema, temporary)).Scan(&definition); err != nil {
		return false, err
	}
	if _, err := sync.tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pgxext_index"); err != nil {
		return false, err
	}
	if _, err := sync.tx.Exec(ctx, "RELEASE SAVEPOINT pgxext_index"); err != nil {
		return false, err
	}
	// pg_get_indexdef renders the name directly after INDEX; replace only it.
	definition = strings.Replace(definition, "INDEX "+sync.names.quote(temporary)+" ON ", "INDEX "+sync.names.quote(current.name)+" ON ", 1)
	return definition == current.definition, nil
}

// releasedIndexes identifies indexes whose dependent foreign keys must be
// released before synchronization. Matching unmarked indexes can be adopted.
func (sync *synchronizer) releasedIndexes(ctx context.Context, model tableModel) ([]int64, error) {
	live, err := sync.readIndexes(ctx, model.sqlName(sync.names))
	if err != nil {
		return nil, err
	}
	var released []int64
	for _, current := range live {
		position := slices.IndexFunc(model.indexes, func(index TableIndex) bool { return indexName(model.table, index) == current.name })
		if position >= 0 {
			index := model.indexes[position]
			digest := fmt.Sprintf("pgxext:%x", sha256.Sum256([]byte(sync.indexSQL(model, index, current.name))))
			if current.comment == digest {
				continue
			}

		}
		released = append(released, current.oid)
	}
	return released, nil
}
