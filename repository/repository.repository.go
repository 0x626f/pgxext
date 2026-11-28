package repository

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/0x626f/pgxext"
)

// Property is a column name.
type Property = string

// Repository builds queries for the table of an entity.
type Repository[T IEntity] struct {
	DataSource  *pgxext.DataSource
	onSelect    func(*SelectQuery[T]) error
	onInsert    func(*InsertQuery[T]) error
	onUpdate    func(*UpdateQuery[T]) error
	onDelete    func(*DeleteQuery[T]) error
	table       string
	properties  []Property
	propertySet map[string]struct{}
	fields      map[Property][]int
	err         error
}

// NewRepository creates the Repository of T's table, addressed by T's Schema
// and Table unless WithSchema overrides the schema. When T implements
// IEntityHook[T], its hooks change every statement. An invalid address is
// returned by every statement the repository builds.
func NewRepository[T IEntity](source *pgxext.DataSource, options ...Option) *Repository[T] {
	var settings repositoryOptions
	for _, option := range options {
		option(&settings)
	}
	entity := newEntity[T]()
	schema := entity.Schema()
	if settings.hasSchema {
		schema = settings.schema
	}

	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	props := inspectProperties(t)
	set := make(map[string]struct{}, len(props))
	for _, p := range props {
		set[p] = struct{}{}
	}
	repository := &Repository[T]{
		DataSource:  source,
		table:       QualifiedName(schema, entity.Table()),
		properties:  props,
		propertySet: set,
		fields:      inspectFields(t),
		err:         ValidateAddress(schema, entity.Table()),
	}
	if hook, ok := any(entity).(IEntityHook[T]); ok {
		repository.onSelect = hook.OnSelect
		repository.onInsert = hook.OnInsert
		repository.onUpdate = hook.OnUpdate
		repository.onDelete = hook.OnDelete
	}
	return repository
}

// Name returns the table the repository queries, qualified by its schema.
func (repository *Repository[T]) Name() string {
	return repository.table
}

// Select starts a SELECT query.
func (repository *Repository[T]) Select() *SelectQuery[T] {
	return &SelectQuery[T]{repo: repository}
}

// Insert starts an INSERT query.
func (repository *Repository[T]) Insert() *InsertQuery[T] {
	return &InsertQuery[T]{repo: repository}
}

// Update starts an UPDATE query.
func (repository *Repository[T]) Update() *UpdateQuery[T] {
	return &UpdateQuery[T]{repo: repository}
}

// Delete starts a DELETE query.
func (repository *Repository[T]) Delete() *DeleteQuery[T] {
	return &DeleteQuery[T]{repo: repository}
}

// validateProperties validates mapped columns. Every statement validates its
// properties before building, so it also reports an invalid table address.
func (repository *Repository[T]) validateProperties(props []Property) error {
	if repository.err != nil {
		return repository.err
	}
	for _, p := range props {
		if strings.Contains(p, ".") {
			if !isQualifiedProperty(p) {
				return fmt.Errorf("%s repository: invalid qualified property %q", repository.table, p)
			}
			continue
		}
		if _, ok := repository.propertySet[p]; !ok {
			return fmt.Errorf("%s repository: unknown property %q", repository.table, p)
		}
	}
	return nil
}

// validateJoin checks that a join names only identifiers, so it cannot carry
// arbitrary SQL.
func (repository *Repository[T]) validateJoin(join JoinClause) error {
	for _, name := range []string{join.table, join.on, join.value} {
		if !isIdentifier(name) && !isQualifiedProperty(name) {
			return fmt.Errorf("%s repository: invalid join identifier %q", repository.table, name)
		}
	}
	if join.alias != "" && !isIdentifier(join.alias) {
		return fmt.Errorf("%s repository: invalid join alias %q", repository.table, join.alias)
	}
	return nil
}

func isQualifiedProperty(p Property) bool {
	parts := strings.SplitSeq(p, ".")
	for part := range parts {
		if !isIdentifier(part) {
			return false
		}
	}
	return true
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

// fieldValue returns the value of the field mapped to property in entity.
func (repository *Repository[T]) fieldValue(entity *T, property Property) (any, error) {
	index, ok := repository.fields[property]
	if !ok {
		return nil, fmt.Errorf("%s repository: unknown property %q", repository.table, property)
	}
	value := reflect.ValueOf(entity).Elem()
	for value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return nil, fmt.Errorf("%s repository: nil entity", repository.table)
		}
		value = value.Elem()
	}
	field := value.FieldByIndex(index)
	if !field.CanInterface() {
		return nil, fmt.Errorf("%s repository: property %q is not readable", repository.table, property)
	}
	return field.Interface(), nil
}

// ── introspection ─────────────────────────────────────────────────────────────

func inspectProperties(t reflect.Type) []Property {
	return collectProperties(t, nil)
}

// collectProperties returns mapped column names.
func collectProperties(t reflect.Type, props []Property) []Property {
	for sf := range t.Fields() {

		// Skip unexported non-anonymous fields.
		if sf.PkgPath != "" && !sf.Anonymous {
			continue
		}

		// Recurse into anonymous embedded structs, but not embedded pointers.
		if sf.Anonymous && sf.Type.Kind() == reflect.Struct {
			props = collectProperties(sf.Type, props)
			continue
		}

		dbTag, tagPresent := sf.Tag.Lookup("db")
		if tagPresent {
			// Strip options: DataSource:"col,omitempty" → "col"
			dbTag, _, _ = strings.Cut(dbTag, ",")
		}

		// Explicitly excluded field.
		if dbTag == "-" {
			continue
		}

		col := dbTag
		if !tagPresent || col == "" {
			col = sf.Name
		}

		props = append(props, col)
	}
	return props
}

// inspectFields returns the field index path of every mapped column, by the
// rules of collectProperties.
func inspectFields(entityType reflect.Type) map[Property][]int {
	fields := map[Property][]int{}
	collectFields(entityType, nil, fields)
	return fields
}

func collectFields(entityType reflect.Type, parent []int, fields map[Property][]int) {
	for field := range entityType.Fields() {
		if field.PkgPath != "" && !field.Anonymous {
			continue
		}
		index := append(slices.Clone(parent), field.Index...)
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			collectFields(field.Type, index, fields)
			continue
		}
		column, tagged := field.Tag.Lookup("db")
		if tagged {
			column, _, _ = strings.Cut(column, ",")
		}
		if column == "-" {
			continue
		}
		if !tagged || column == "" {
			column = field.Name
		}
		fields[column] = index
	}
}
