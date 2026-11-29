package migration

import (
	"context"
	"crypto/rand"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

type enumType struct {
	name   string
	values []string
}

func (enum enumType) Name() string     { return enum.name }
func (enum enumType) Values() []string { return slices.Clone(enum.values) }

// Enum declares an enum, retaining an independent copy of values.
func Enum(name string, values ...string) IType {
	return enumType{name: name, values: slices.Clone(values)}
}

func mergeTypes(types []IType, models []tableModel) ([]enumModel, error) {
	var enums []enumModel
	add := func(enum enumModel) error {
		if !referenceTablePattern.MatchString(enum.qualifiedName()) || len(enum.name) > maxIdentifier || len(enum.schema) > maxIdentifier {
			return fmt.Errorf("%w: invalid enum name %q", ErrInvalidTag, enum.qualifiedName())
		}
		index := slices.IndexFunc(enums, func(current enumModel) bool { return current.qualifiedName() == enum.qualifiedName() })
		if index < 0 {
			enums = append(enums, enumModel{schema: enum.schema, name: enum.name})
			index = len(enums) - 1
		}
		for _, label := range enum.labels {
			if label == "" || len(label) > maxIdentifier {
				return fmt.Errorf("%w: invalid enum label", ErrInvalidTag)
			}
			if !slices.Contains(enums[index].labels, label) {
				enums[index].labels = append(enums[index].labels, label)
			}
		}
		return nil
	}
	for _, declaration := range types {
		if declaration == nil || reflect.ValueOf(declaration).Kind() == reflect.Pointer && reflect.ValueOf(declaration).IsNil() {
			return nil, fmt.Errorf("%w: nil type", ErrInvalidTag)
		}
		schema, name, qualified := strings.Cut(declaration.Name(), ".")
		if !qualified {
			name, schema = schema, ""
		}
		if err := add(enumModel{schema: schema, name: name, labels: declaration.Values()}); err != nil {
			return nil, err
		}
	}
	for _, model := range models {
		for _, enum := range model.enums() {
			if err := add(enum); err != nil {
				return nil, err
			}
		}
	}
	return enums, nil
}

// additiveTypes never removes labels. New labels follow the previous declared
// label; a new first label precedes the first existing declared label.
func (sync *synchronizer) additiveTypes(ctx context.Context, enums []enumModel) error {
	for _, enum := range enums {
		if enum.schema != "" {
			exists, err := schemaExists(ctx, sync.tx, enum.schema)
			if err != nil {
				return err
			}
			if !exists {
				if err := sync.apply(ctx, "CREATE SCHEMA "+sync.names.quote(enum.schema)); err != nil {
					return err
				}
			}
		}
		name := enum.sqlName(sync.names)
		labels, exists, err := readEnum(ctx, sync.tx, name)
		if err != nil {
			return err
		}
		if !exists {
			if err := sync.apply(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")"); err != nil {
				return err
			}
			continue
		}
		for index, label := range enum.labels {
			if slices.Contains(labels, label) {
				continue
			}
			statement := "ALTER TYPE " + name + " ADD VALUE IF NOT EXISTS " + quoteLiteral(label)
			if index > 0 {
				statement += " AFTER " + quoteLiteral(enum.labels[index-1])
			} else if next := slices.IndexFunc(enum.labels, func(candidate string) bool { return slices.Contains(labels, candidate) }); next >= 0 {
				statement += " BEFORE " + quoteLiteral(enum.labels[next])
			}
			if err := sync.apply(ctx, statement); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sync *synchronizer) resolveTypes(ctx context.Context, models []tableModel, enums []enumModel) error {
	for modelIndex := range models {
		for columnIndex := range models[modelIndex].columns {
			column := &models[modelIndex].columns[columnIndex]
			if column.enum != nil {
				index := slices.IndexFunc(enums, func(enum enumModel) bool { return enum.qualifiedName() == column.enum.qualifiedName() })
				if index >= 0 {
					column.enum = &enums[index]
				}
				continue
			}
			index := slices.IndexFunc(enums, func(enum enumModel) bool { return enum.qualifiedName() == column.sqlType })
			if index >= 0 {
				column.enum = &enums[index]
				continue
			}
			// A declared array need not exist until the types phase finishes.
			if slices.ContainsFunc(enums, func(enum enumModel) bool { return enum.qualifiedName() == parseTypeName(column.sqlType).base }) {
				continue
			}
			// Checking to_regtype also permits built-in types, domains and arrays.
			var exists bool
			if err := sync.tx.QueryRow(ctx, `SELECT to_regtype($1) IS NOT NULL`, column.sqlType).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("%w: %s.%s: %s", ErrUndeclaredType, models[modelIndex].name(), column.name, column.sqlType)
			}
		}
	}
	return nil
}

func (sync *synchronizer) dropTypes(ctx context.Context, enums []enumModel) error {
	for _, enum := range enums {
		name := enum.sqlName(sync.names)
		_, exists, err := readEnum(ctx, sync.tx, name)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		used, err := typeInUse(ctx, sync.tx, name)
		if err != nil {
			return err
		}
		if !used {
			if err := sync.apply(ctx, "DROP TYPE "+name); err != nil {
				return err
			}
		}
	}
	return nil
}

// preparePlannedTypes simulates the committed type catalog inside the planning
// transaction. Temporary enum conversions are hidden from the public plan.
func (sync *synchronizer) preparePlannedTypes(ctx context.Context, enums []enumModel, models []tableModel) error {
	plan := sync.plan
	sync.plan = &Plan{}
	defer func() { sync.plan = plan }()
	for _, enum := range enums {
		if enum.schema != "" {
			if err := sync.schemas(ctx, []tableModel{{schema: enum.schema}}); err != nil {
				return err
			}
		}
		labels, exists, err := readEnum(ctx, sync.tx, enum.sqlName(sync.names))
		if err != nil {
			return err
		}
		if !exists {
			if err := sync.enum(ctx, enum, models); err != nil {
				return err
			}
			continue
		}
		if !slices.ContainsFunc(enum.labels, func(label string) bool { return !slices.Contains(labels, label) }) {
			continue
		}
		combined := enum
		combined.labels = slices.Clone(labels)
		for index, label := range enum.labels {
			if slices.Contains(combined.labels, label) {
				continue
			}
			position := len(combined.labels)
			if index > 0 {
				position = slices.Index(combined.labels, enum.labels[index-1]) + 1
			} else if next := slices.IndexFunc(enum.labels, func(candidate string) bool { return slices.Contains(labels, candidate) }); next >= 0 {
				position = slices.Index(combined.labels, enum.labels[next])
			}
			combined.labels = slices.Insert(combined.labels, position, label)
		}
		if err := sync.simulateEnum(ctx, combined); err != nil {
			return err
		}
	}
	return nil
}

func (sync *synchronizer) simulateEnum(ctx context.Context, enum enumModel) error {
	name := enum.sqlName(sync.names)
	users, err := readTypeUsers(ctx, sync.tx, name)
	if err != nil {
		return err
	}
	type conversion struct {
		table  string
		column liveColumn
	}
	var conversions []conversion
	var constraints []liveConstraint
	var indexes []liveIndex
	seen := map[string]struct{}{}
	addConstraint := func(constraint liveConstraint) {
		key := constraint.table + "\x00" + constraint.name
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			constraints = append(constraints, constraint)
		}
	}
	for _, user := range users {
		var root bool
		if err := sync.tx.QueryRow(ctx, `SELECT relkind IN ('r', 'p') AND NOT relispartition FROM pg_class WHERE oid = $1::regclass`, user.table).Scan(&root); err != nil {
			return err
		}
		if !root {
			continue
		}
		columns, err := readColumns(ctx, sync.tx, user.table)
		if err != nil {
			return err
		}
		if index := slices.IndexFunc(columns, func(column liveColumn) bool { return column.name == user.column }); index >= 0 {
			conversions = append(conversions, conversion{table: user.table, column: columns[index]})
		}
		liveIndexes, err := sync.readIndexes(ctx, user.table)
		if err != nil {
			return err
		}
		for _, index := range liveIndexes {
			if !slices.ContainsFunc(indexes, func(current liveIndex) bool { return current.oid == index.oid }) {
				indexes = append(indexes, index)
			}
		}
		local, err := readConstraints(ctx, sync.tx, user.table)
		if err != nil {
			return err
		}
		for _, constraint := range local {
			addConstraint(constraint)
		}
		referencing, err := readReferencingKeys(ctx, sync.tx, user.table)
		if err != nil {
			return err
		}
		for _, constraint := range referencing {
			addConstraint(constraint)
		}
	}
	slices.SortStableFunc(constraints, func(left, right liveConstraint) int { return boolOrder(left.kind != "f", right.kind != "f") })
	for _, constraint := range constraints {
		if _, err := sync.tx.Exec(ctx, "ALTER TABLE "+constraint.table+" DROP CONSTRAINT "+sync.names.quote(constraint.name)); err != nil {
			return err
		}
	}
	for _, index := range indexes {
		if _, err := sync.tx.Exec(ctx, "DROP INDEX "+sync.names.qualified(index.schema, index.name)); err != nil {
			return err
		}
	}
	replacement := "pgxext_enum_" + strings.ToLower(rand.Text())
	if _, err := sync.tx.Exec(ctx, "ALTER TYPE "+name+" RENAME TO "+sync.names.quote(replacement)); err != nil {
		return err
	}
	if _, err := sync.tx.Exec(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")"); err != nil {
		return err
	}
	for _, conversion := range conversions {
		column := conversion.column
		alter := "ALTER TABLE " + conversion.table + " ALTER COLUMN " + sync.names.quote(column.name)
		if column.defaultSQL != "" {
			if _, err := sync.tx.Exec(ctx, alter+" DROP DEFAULT"); err != nil {
				return err
			}
		}
		through := "::text"
		if strings.HasSuffix(column.sqlType, "[]") {
			through = "::text[]"
		}
		if _, err := sync.tx.Exec(ctx, alter+" TYPE "+column.sqlType+" USING "+sync.names.quote(column.name)+through+"::"+column.sqlType); err != nil {
			return err
		}
		if column.defaultSQL != "" {
			if _, err := sync.tx.Exec(ctx, alter+" SET DEFAULT "+column.defaultSQL); err != nil {
				return err
			}
		}
	}
	for _, index := range indexes {
		if _, err := sync.tx.Exec(ctx, index.definition); err != nil {
			return err
		}
		if index.comment != "" {
			if _, err := sync.tx.Exec(ctx, "COMMENT ON INDEX "+sync.names.qualified(index.schema, index.name)+" IS "+quoteLiteral(index.comment)); err != nil {
				return err
			}
		}
	}
	for _, constraint := range slices.Backward(constraints) {
		if _, err := sync.tx.Exec(ctx, "ALTER TABLE "+constraint.table+" ADD CONSTRAINT "+sync.names.quote(constraint.name)+" "+constraint.definition); err != nil {
			return err
		}
	}
	// Keep the old type until rollback: functions or views outside the run
	// may still depend on it, while additive Up would leave their type intact.
	return nil
}
