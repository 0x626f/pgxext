package repository

import (
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// IEntity is a struct mapped to a table: its db-tagged fields are the columns
// of Table in Schema. Repository and the migration package address tables only
// through it.
//
// Implement all methods on the value receiver so that the entity type and its
// pointer satisfy IEntity; a Repository calls them on a new zero entity. An
// empty Schema leaves the table unqualified, resolved by the search_path. An
// entity may also implement IEntityHook.
type IEntity interface {
	Table() string
	Schema() string
	Indexes() []TableIndex
}

// IEntityHook is optionally implemented by an entity type T to change every
// statement a Repository[T] runs on its table; an entity without it runs every
// statement unchanged. T is the repository's entity type: an entity used as a
// pointer, Repository[*Account], implements IEntityHook[*Account].
//
// The repository takes the hooks of a new zero entity once, when it is
// created, and calls them whenever it builds a statement (Build, Execute and
// every other execution method) with a copy of the query, so the caller's
// query is never changed and building it twice applies the hooks once each
// time. A hook may call any builder method of the copy; it sees the
// statement, never the values of the entities it writes. Every statement
// shares the hook's receiver, so a hook must not change it. A returned error
// stops the statement before it reaches the database.
//
// The repository does not inspect how an entity gets its hooks; these rules
// are the caller's to follow:
//
//   - Implement every hook on the value receiver, as IEntity. Hooks on the
//     pointer receiver of an entity type used by value never run.
//   - Embed entity properties by value, instantiated with the entity type. A
//     property embedded by pointer is nil in the zero entity, so its hooks
//     panic, and its columns are not mapped.
//   - An entity that embeds one property inherits its hooks. Go promotes none
//     of the hooks of an entity that embeds several, so it must implement
//     IEntityHook itself, or none of them run.
//
// An entity combining properties usually calls OnSelect, OnInsert, OnUpdate
// and OnDelete with them:
//
//	func (account Account) OnUpdate(query *repository.UpdateQuery[Account]) error {
//		return repository.OnUpdate(query,
//			account.PrimaryKeyUUIDEntityProperty,
//			account.CreatedAtEntityProperty,
//			account.UpdatedAtEntityProperty,
//		)
//	}
type IEntityHook[T IEntity] interface {
	OnSelect(query *SelectQuery[T]) error
	OnInsert(query *InsertQuery[T]) error
	OnUpdate(query *UpdateQuery[T]) error
	OnDelete(query *DeleteQuery[T]) error
}

// Columns of the entity properties.
const (
	createdAtProperty Property = "created_at"
	updatedAtProperty Property = "updated_at"
	idProperty        Property = "id"
)

// CreatedAtEntityProperty is an embeddable created_at column of type
// timestamp with time zone, NOT NULL DEFAULT now(), for the entity type T.
// The property keeps it immutable: updates drop a Set of created_at. Other
// statements are unchanged.
type CreatedAtEntityProperty[T IEntity] struct {
	CreatedAt time.Time `db:"created_at" json:"createdAt" migrate:"default:now()"`
}

func (CreatedAtEntityProperty[T]) OnSelect(*SelectQuery[T]) error { return nil }
func (CreatedAtEntityProperty[T]) OnInsert(*InsertQuery[T]) error { return nil }

func (CreatedAtEntityProperty[T]) OnUpdate(query *UpdateQuery[T]) error {
	query.Unset(createdAtProperty)
	return nil
}

func (CreatedAtEntityProperty[T]) OnDelete(*DeleteQuery[T]) error { return nil }

// UpdatedAtEntityProperty is an embeddable updated_at column of type
// timestamp with time zone, NOT NULL DEFAULT now(), for the entity type T.
// Updates set it to now(), replacing a Set of updated_at. Other statements are
// unchanged. The update of an upsert (OnConflict, UpdateOnConflict) is not an
// UpdateQuery: assign it there when it should change.
type UpdatedAtEntityProperty[T IEntity] struct {
	UpdatedAt time.Time `db:"updated_at" json:"updatedAt" migrate:"default:now()"`
}

func (UpdatedAtEntityProperty[T]) OnSelect(*SelectQuery[T]) error { return nil }
func (UpdatedAtEntityProperty[T]) OnInsert(*InsertQuery[T]) error { return nil }

func (UpdatedAtEntityProperty[T]) OnUpdate(query *UpdateQuery[T]) error {
	// now() is the transaction's start, as the column default.
	query.Unset(updatedAtProperty).Set(updatedAtProperty, Raw("now()"))
	return nil
}

func (UpdatedAtEntityProperty[T]) OnDelete(*DeleteQuery[T]) error { return nil }

// PrimaryKeyUUIDEntityProperty is an embeddable id primary key of type uuid,
// DEFAULT gen_random_uuid(), for the entity type T. The property keeps it
// immutable: updates drop a Set of id. Other statements are unchanged.
type PrimaryKeyUUIDEntityProperty[T IEntity] struct {
	ID pgtype.UUID `db:"id" json:"id" migrate:"pk;default:gen_random_uuid()"`
}

func (PrimaryKeyUUIDEntityProperty[T]) OnSelect(*SelectQuery[T]) error { return nil }
func (PrimaryKeyUUIDEntityProperty[T]) OnInsert(*InsertQuery[T]) error { return nil }

func (PrimaryKeyUUIDEntityProperty[T]) OnUpdate(query *UpdateQuery[T]) error {
	query.Unset(idProperty)
	return nil
}

func (PrimaryKeyUUIDEntityProperty[T]) OnDelete(*DeleteQuery[T]) error { return nil }

// PrimaryKeySequenceEntityProperty is an embeddable id primary key of type
// bigint GENERATED BY DEFAULT AS IDENTITY, the standard form of bigserial, for
// the entity type T. The property keeps it immutable: updates drop a Set of
// id. Other statements are unchanged.
type PrimaryKeySequenceEntityProperty[T IEntity] struct {
	ID int64 `db:"id" json:"id" migrate:"pk;identity"`
}

func (PrimaryKeySequenceEntityProperty[T]) OnSelect(*SelectQuery[T]) error { return nil }
func (PrimaryKeySequenceEntityProperty[T]) OnInsert(*InsertQuery[T]) error { return nil }

func (PrimaryKeySequenceEntityProperty[T]) OnUpdate(query *UpdateQuery[T]) error {
	query.Unset(idProperty)
	return nil
}

func (PrimaryKeySequenceEntityProperty[T]) OnDelete(*DeleteQuery[T]) error { return nil }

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

// NoIndexes supplies Indexes for entities without secondary indexes.
type NoIndexes struct{}

func (NoIndexes) Indexes() []TableIndex { return nil }
