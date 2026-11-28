package repository

import (
	"fmt"
	"reflect"
)

// IEntity is a struct mapped to a table: its db-tagged fields are the columns
// of Table in Schema. Repository and the migration package address tables only
// through it.
//
// Implement both methods on the value receiver so that the entity type and its
// pointer satisfy IEntity; a Repository calls them on a new zero entity. An
// empty Schema leaves the table unqualified, resolved by the search_path.
type IEntity interface {
	Table() string
	Schema() string
}

// QualifiedName returns schema.table, or table when schema is empty.
func QualifiedName(schema, table string) string {
	if schema == "" {
		return table
	}
	return schema + "." + table
}

// ValidateAddress checks that schema and table are identifiers that can be
// written unquoted: schema may be empty, table may not.
func ValidateAddress(schema, table string) error {
	if !isIdentifier(table) {
		return fmt.Errorf("%w: table %q", ErrInvalidAddress, table)
	}
	if schema != "" && !isIdentifier(schema) {
		return fmt.Errorf("%w: schema %q", ErrInvalidAddress, schema)
	}
	return nil
}

// Option configures a Repository.
type Option func(*repositoryOptions)

type repositoryOptions struct {
	schema    string
	hasSchema bool
}

// WithSchema overrides the entity's Schema, for a table that each deployment
// places in a schema of its own.
func WithSchema(schema string) Option {
	return func(options *repositoryOptions) {
		options.schema, options.hasSchema = schema, true
	}
}

// newEntity returns a zero entity whose methods can be called: a new value for
// a pointer type, so value and pointer receivers both work.
func newEntity[T IEntity]() T {
	var zero T
	if entityType := reflect.TypeFor[T](); entityType.Kind() == reflect.Pointer {
		return reflect.New(entityType.Elem()).Interface().(T)
	}
	return zero
}
