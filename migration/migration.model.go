package migration

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/0x626f/pgxext/repository"
)

// maxIdentifier is PostgreSQL's identifier length (NAMEDATALEN - 1).
const maxIdentifier = 63

// tableModel is the table an entity describes.
type tableModel struct {
	schema    string
	table     string
	columns   []columnModel
	indexes   []repository.TableIndex
	partition Partitioning
	// declared are the table constraints of IEntityConstraints, under the
	// declared column names and without definitions.
	declared []constraintModel
}

// columnModel is one column: its db name, type, nullability, default and
// single-column constraints.
type columnModel struct {
	name       string
	sqlType    string
	enum       *enumModel
	notNull    bool
	defaultSQL string
	identity   bool
	primary    bool
	unique     bool
	check      string
	references *reference
	was        string
	// force applies a lossy type change with an explicit cast instead of
	// refusing it.
	force bool
}

// enumModel is an enum type declared by a type:<name>[…] option, created in
// the schema of the entity that declares it.
type enumModel struct {
	schema string
	name   string
	labels []string
}

// reference is the target of a FOREIGN KEY: the referenced table and its
// columns, one for each column of the key.
type reference struct {
	table    string
	columns  []string
	onDelete string
	onUpdate string
}

// constraintModel is a named table constraint. A foreign key also carries
// its columns and target, to render the definition once the referenced table's
// catalog name is known.
type constraintModel struct {
	name string
	// kind is the pg_constraint contype: p, u, c or f.
	kind       string
	definition string
	columns    []string
	// check is the expression of a CHECK declared by IEntityConstraints.
	check      string
	references *reference
}

// newTableModel maps entity to its table. A nil pointer entity maps its type.
func newTableModel(entity repository.IEntity) (tableModel, error) {
	if entity == nil {
		return tableModel{}, fmt.Errorf("%w: nil entity", ErrInvalidEntity)
	}
	var placedSchema *string
	for {
		placed, ok := entity.(placedEntity)
		if !ok {
			break
		}
		if placedSchema == nil {
			placedSchema = new(placed.schema)
		}
		entity = placed.IEntity
		if entity == nil {
			return tableModel{}, fmt.Errorf("%w: nil placed entity", ErrInvalidEntity)
		}
	}
	entityType := reflect.TypeOf(entity)
	value := reflect.ValueOf(entity)
	if entityType.Kind() == reflect.Pointer {
		if value.IsNil() {
			entity = reflect.New(entityType.Elem()).Interface().(repository.IEntity)
		}
		entityType = entityType.Elem()
	}
	if entityType.Kind() != reflect.Struct {
		return tableModel{}, fmt.Errorf("%w: %s is not a struct", ErrInvalidEntity, entityType)
	}

	schema := entity.Schema()
	if placedSchema != nil {
		schema = *placedSchema
	}
	model := tableModel{schema: schema, table: entity.Table(), indexes: entity.Indexes()}
	if err := repository.ValidateAddress(model.schema, model.table); err != nil {
		return tableModel{}, fmt.Errorf("%w: %s: %w", ErrInvalidEntity, entityType, err)
	}
	// PostgreSQL folds the unquoted names the migrator writes to lowercase,
	// so only lowercase names compare equal to the catalog.
	if !identifierPattern.MatchString(model.table) || model.schema != "" && !identifierPattern.MatchString(model.schema) {
		return tableModel{}, fmt.Errorf("%w: %s: schema %q and table %q must be lowercase identifiers", ErrInvalidEntity, entityType, model.schema, model.table)
	}
	if partitioned, ok := entity.(IEntityPartitioning); ok {
		model.partition = partitioned.Partitioning()
	}
	if err := model.collectColumns(entityType); err != nil {
		return tableModel{}, fmt.Errorf("%w: %s: %w", ErrInvalidEntity, model.name(), err)
	}
	if constrained, ok := entity.(IEntityConstraints); ok {
		declared, err := model.tableConstraints(constrained.Constraints())
		if err != nil {
			return tableModel{}, fmt.Errorf("%w: %s: %w", ErrInvalidEntity, model.name(), err)
		}
		model.declared = declared
	}
	if err := model.requireDistinctConstraints(); err != nil {
		return tableModel{}, fmt.Errorf("%w: %s: %w", ErrInvalidEntity, model.name(), err)
	}
	if err := model.validatePartitioning(); err != nil {
		return tableModel{}, err
	}
	if err := model.validateIndexes(); err != nil {
		return tableModel{}, err
	}
	return model, nil
}

// requireDistinctConstraints rejects two constraints of the table that get
// the same name, such as a unique tag and a Unique over the same column.
func (model tableModel) requireDistinctConstraints() error {
	seen := map[string]struct{}{}
	for _, constraint := range model.constraints(namer{}) {
		if _, taken := seen[constraint.name]; taken {
			return fmt.Errorf("constraint %q is declared twice", constraint.name)
		}
		seen[constraint.name] = struct{}{}
	}
	return nil
}

// name returns the table qualified by its schema, unquoted: the key that
// tells entities apart.
func (model tableModel) name() string {
	return repository.QualifiedName(model.schema, model.table)
}

// sqlName returns the table as statements write it.
func (model tableModel) sqlName(names namer) string {
	return names.qualified(model.schema, model.table)
}

// collectColumns maps the fields of entityType by the repository's rules: db
// names a column, "-" skips a field, an untagged exported field uses its name
// and anonymous embedded structs contribute their fields.
func (model *tableModel) collectColumns(entityType reflect.Type) error {
	for field := range entityType.Fields() {
		if field.PkgPath != "" && !field.Anonymous {
			continue
		}
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			if err := model.collectColumns(field.Type); err != nil {
				return err
			}
			continue
		}
		name, tagged := field.Tag.Lookup("db")
		if tagged {
			name, _, _ = strings.Cut(name, ",")
		}
		if name == "-" {
			continue
		}
		if !tagged || name == "" {
			name = field.Name
		}
		column, err := model.newColumn(name, field)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(model.columns, func(existing columnModel) bool { return existing.name == column.name }) {
			return fmt.Errorf("column %q is mapped twice", column.name)
		}
		model.columns = append(model.columns, column)
	}
	return nil
}

func (model *tableModel) newColumn(name string, field reflect.StructField) (columnModel, error) {
	if !identifierPattern.MatchString(name) {
		return columnModel{}, fmt.Errorf("column %q of field %s is not a lowercase identifier; set its db tag", name, field.Name)
	}
	tag, err := parseTag(field.Tag.Get(TagName))
	if err != nil {
		return columnModel{}, fmt.Errorf("field %s: %w", field.Name, err)
	}
	column := columnModel{
		name:       name,
		sqlType:    tag.sqlType,
		defaultSQL: tag.defaultSQL,
		identity:   tag.identity,
		primary:    tag.primary,
		unique:     tag.unique,
		check:      tag.check,
		references: tag.references,
		was:        tag.was,
		force:      tag.force,
	}
	// An unqualified referenced table is in the entity's schema.
	if column.references != nil && model.schema != "" && !strings.Contains(column.references.table, ".") {
		qualified := *column.references
		qualified.table = model.schema + "." + qualified.table
		column.references = &qualified
	}
	inferred, nullable, inferErr := inferType(field.Type)
	switch {
	case tag.enum != nil:
		enum := *tag.enum
		if enum.schema == "" {
			enum.schema = model.schema
		}
		column.enum = &enum
	case column.sqlType == "":
		if inferErr != nil {
			return columnModel{}, fmt.Errorf("field %s: %w", field.Name, inferErr)
		}
		column.sqlType = inferred
	}
	column.notNull = !nullable
	switch {
	case tag.nullable:
		column.notNull = false
	case tag.notNull, tag.primary:
		column.notNull = true
	}
	return column, nil
}

// enums returns the enum types the table's columns declare.
func (model tableModel) enums() []enumModel {
	var enums []enumModel
	for _, column := range model.columns {
		if column.enum != nil {
			enums = append(enums, *column.enum)
		}
	}
	return enums
}

// constraints returns the table's constraints, named as PostgreSQL names
// them by default: the primary key over every pk column in field order, then
// each column's UNIQUE, CHECK and FOREIGN KEY constraints, then the table
// constraints of IEntityConstraints in declaration order.
func (model tableModel) constraints(names namer) []constraintModel {
	var constraints []constraintModel
	var primary []string
	for _, column := range model.columns {
		if column.primary {
			primary = append(primary, column.name)
		}
	}
	if len(primary) > 0 {
		constraints = append(constraints, constraintModel{
			name:       constraintName(model.table, "", "pkey"),
			kind:       "p",
			definition: "PRIMARY KEY (" + names.list(primary) + ")",
		})
	}
	for _, column := range model.columns {
		if column.unique {
			constraints = append(constraints, constraintModel{
				name:       constraintName(model.table, column.name, "key"),
				kind:       "u",
				definition: "UNIQUE (" + names.quote(column.name) + ")",
			})
		}
		if column.check != "" {
			constraints = append(constraints, constraintModel{
				name:       constraintName(model.table, column.name, "check"),
				kind:       "c",
				definition: "CHECK (" + column.check + ")",
			})
		}
		if column.references != nil {
			constraints = append(constraints, constraintModel{
				name:       constraintName(model.table, column.name, "fkey"),
				kind:       "f",
				definition: column.references.definition(names, []string{column.name}, names.path(column.references.table)),
				columns:    []string{column.name},
				references: column.references,
			})
		}
	}
	for _, constraint := range model.declared {
		switch constraint.kind {
		case "u":
			constraint.definition = "UNIQUE (" + names.list(constraint.columns) + ")"
		case "c":
			constraint.definition = "CHECK (" + constraint.check + ")"
		case "f":
			constraint.definition = constraint.references.definition(names, constraint.columns, names.path(constraint.references.table))
		}
		constraints = append(constraints, constraint)
	}
	return constraints
}

// constraintName returns table_column_suffix (table_suffix without a column),
// truncated to the identifier length.
func constraintName(table, column, suffix string) string {
	name := table + "_" + suffix
	if column != "" {
		name = table + "_" + column + "_" + suffix
	}
	return derivedName(name)
}

// definition renders the FOREIGN KEY of columns with the referenced table
// written as table, in the form pg_get_constraintdef returns.
func (target reference) definition(names namer, columns []string, table string) string {
	definition := "FOREIGN KEY (" + names.list(columns) + ") REFERENCES " + table + "(" + names.list(target.columns) + ")"
	if target.onUpdate != "" && target.onUpdate != "NO ACTION" {
		definition += " ON UPDATE " + target.onUpdate
	}
	if target.onDelete != "" && target.onDelete != "NO ACTION" {
		definition += " ON DELETE " + target.onDelete
	}
	return definition
}

// typeSQL returns the column's type as statements write it.
func (column columnModel) typeSQL(names namer) string {
	if column.enum != nil {
		return column.enum.sqlName(names)
	}
	return column.sqlType
}

// definition renders the column for CREATE TABLE and ADD COLUMN.
func (column columnModel) definition(names namer) string {
	definition := names.quote(column.name) + " " + column.typeSQL(names)
	if column.identity {
		definition += " GENERATED BY DEFAULT AS IDENTITY"
	}
	if column.notNull {
		definition += " NOT NULL"
	}
	if column.defaultSQL != "" {
		definition += " DEFAULT " + column.defaultSQL
	}
	return definition
}

// qualifiedName returns the enum type qualified by its schema, unquoted: the
// key that tells enums apart.
func (enum enumModel) qualifiedName() string {
	return repository.QualifiedName(enum.schema, enum.name)
}

// sqlName returns the enum type as statements write it.
func (enum enumModel) sqlName(names namer) string {
	return names.qualified(enum.schema, enum.name)
}

// labelsSQL renders the labels as a list of string literals.
func (enum enumModel) labelsSQL() string {
	literals := make([]string, len(enum.labels))
	for index, label := range enum.labels {
		literals[index] = quoteLiteral(label)
	}
	return strings.Join(literals, ", ")
}

// quoteLiteral renders value as a SQL string literal.
func quoteLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// derivedName preserves short names and avoids collisions after truncation.
func derivedName(name string) string {
	if len(name) <= maxIdentifier {
		return name
	}
	digest := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s_%x", name[:maxIdentifier-13], digest[:6])
}
