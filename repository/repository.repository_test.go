package repository

import (
	"errors"
	"reflect"
	"testing"
)

// ---------------------------------------------------------------------------
// Test structs
// ---------------------------------------------------------------------------

type simpleStruct struct {
	NoIndexes
	ID   int    `db:"id"`
	Name string `db:"name"`
	Age  int    `db:"age"`
}

func (simpleStruct) Table() string  { return "users" }
func (simpleStruct) Schema() string { return "" }

type withOptions struct {
	ID   int    `db:"id,omitempty"`
	Name string `db:"name,omitempty"`
}

type withSkipped struct {
	ID       int    `db:"id"`
	Internal string `db:"-"`
	Name     string `db:"name"`
}

type withNoTag struct {
	ID   int    `db:"id"`
	Name string // no tag → field name used
}

type unexportedFields struct {
	ID       int    `db:"id"`
	internal string `db:"internal"` //nolint:unused // intentionally unexported
}

type embeddedBase struct {
	CreatedAt string `db:"created_at"`
	UpdatedAt string `db:"updated_at"`
}

type withEmbedded struct {
	ID   int    `db:"id"`
	Name string `db:"name"`
	embeddedBase
}

type deepEmbedded struct {
	withEmbedded
	Extra string `db:"extra"`
}

type withEmbeddedPointer struct {
	ID            int `db:"id"`
	*embeddedBase     // embedded pointer — must NOT be recursed into
}

type allSkipped struct {
	A string `db:"-"`
	B string `db:"-"`
}

type empty struct{}

// ---------------------------------------------------------------------------
// NewRepository
// ---------------------------------------------------------------------------

func TestNewRepository_Name(t *testing.T) {
	tbl := NewRepository[simpleStruct](nil)
	if tbl.table != "users" {
		t.Errorf("table = %q, want %q", tbl.table, "users")
	}
}

// scopedEntity declares its schema and implements IEntity on the pointer
// receiver.
type scopedEntity struct {
	NoIndexes
	ID int `db:"id"`
}

func (*scopedEntity) Table() string  { return "events" }
func (*scopedEntity) Schema() string { return "audit" }

// invalidEntity has a table name that cannot be written unquoted.
type invalidEntity struct {
	NoIndexes
	ID int `db:"id"`
}

func (invalidEntity) Table() string  { return "events; DROP TABLE users" }
func (invalidEntity) Schema() string { return "" }

func TestNewRepositoryAddressesTheEntityTable(t *testing.T) {
	for name, test := range map[string]struct {
		table string
		want  string
	}{
		"schema from entity":   {NewRepository[*scopedEntity](nil).Name(), "audit.events"},
		"schema overridden":    {NewRepository[*scopedEntity](nil, WithSchema("tenant")).Name(), "tenant.events"},
		"schema cleared":       {NewRepository[*scopedEntity](nil, WithSchema("")).Name(), "events"},
		"unqualified by value": {NewRepository[simpleStruct](nil).Name(), "users"},
	} {
		t.Run(name, func(t *testing.T) {
			if test.table != test.want {
				t.Fatalf("Name() = %q, want %q", test.table, test.want)
			}
		})
	}
	sql, _, err := NewRepository[*scopedEntity](nil).Select().Build()
	if want := "SELECT id FROM audit.events"; err != nil || sql != want {
		t.Fatalf("Build = %q, %v; want %q", sql, err, want)
	}
}

func TestNewRepositoryRejectsInvalidAddresses(t *testing.T) {
	if _, _, err := NewRepository[invalidEntity](nil).Select().Build(); !errors.Is(err, ErrInvalidAddress) {
		t.Fatalf("invalid table: err = %v, want ErrInvalidAddress", err)
	}
	if _, _, err := NewRepository[*scopedEntity](nil, WithSchema("a-b")).Delete().Build(); !errors.Is(err, ErrInvalidAddress) {
		t.Fatalf("invalid schema: err = %v, want ErrInvalidAddress", err)
	}
}

func TestNewRepository_PropertiesPopulated(t *testing.T) {
	tbl := NewRepository[simpleStruct](nil)
	want := []Property{"id", "name", "age"}
	if !reflect.DeepEqual(tbl.properties, want) {
		t.Errorf("properties = %v, want %v", tbl.properties, want)
	}
}

func TestValidateProperties_QualifiedIdentifierAllowed(t *testing.T) {
	tbl := NewRepository[simpleStruct](nil)
	if err := tbl.validateProperties([]Property{"users.name", "public.users.id"}); err != nil {
		t.Fatalf("validateProperties: %v", err)
	}
}

func TestValidateProperties_InvalidQualifiedIdentifierRejected(t *testing.T) {
	tbl := NewRepository[simpleStruct](nil)
	if err := tbl.validateProperties([]Property{"users.name;DROP"}); err == nil {
		t.Fatal("expected error for invalid qualified property, got nil")
	}
}

// ---------------------------------------------------------------------------
// inspectProperties — tag rules
// ---------------------------------------------------------------------------

func TestInspect_ExplicitDBTag(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[simpleStruct]())
	want := []Property{"id", "name", "age"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_TagOptionsStripped(t *testing.T) {
	// db:"col,omitempty" → column name must be "col", not "col,omitempty"
	got := inspectProperties(reflect.TypeFor[withOptions]())
	want := []Property{"id", "name"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_DashSkipsField(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[withSkipped]())
	want := []Property{"id", "name"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_NoTagUsesFieldName(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[withNoTag]())
	want := []Property{"id", "Name"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_UnexportedFieldSkipped(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[unexportedFields]())
	want := []Property{"id"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------------------
// inspectProperties — embedding rules
// ---------------------------------------------------------------------------

func TestInspect_AnonymousEmbeddedStructRecursed(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[withEmbedded]())
	// embeddedBase fields follow the outer fields in declaration order
	want := []Property{"id", "name", "created_at", "updated_at"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_DeepEmbeddingRecursed(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[deepEmbedded]())
	want := []Property{"id", "name", "created_at", "updated_at", "extra"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInspect_EmbeddedPointerNotRecursed(t *testing.T) {
	// *embeddedBase is an embedded pointer: pgx does not recurse into it but
	// also does not skip it — it falls through to the tag-lookup path and
	// records the type name ("embeddedBase") as the column name, exactly as
	// pgx's computeNamedStructFields does.
	got := inspectProperties(reflect.TypeFor[withEmbeddedPointer]())
	want := []Property{"id", "embeddedBase"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------------------
// Edge cases
// ---------------------------------------------------------------------------

func TestInspect_AllSkipped(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[allSkipped]())
	if len(got) != 0 {
		t.Errorf("expected empty properties, got %v", got)
	}
}

func TestInspect_EmptyStruct(t *testing.T) {
	got := inspectProperties(reflect.TypeFor[empty]())
	if len(got) != 0 {
		t.Errorf("expected empty properties, got %v", got)
	}
}

func TestInspect_PointerToStruct(t *testing.T) {
	// NewRepository[T] must handle *T transparently.
	tbl := NewRepository[*simpleStruct](nil)
	want := []Property{"id", "name", "age"}
	if !reflect.DeepEqual(tbl.properties, want) {
		t.Errorf("properties = %v, want %v", tbl.properties, want)
	}
}

// ---------------------------------------------------------------------------
// Determinism
// ---------------------------------------------------------------------------

func TestInspect_Deterministic(t *testing.T) {
	// Repeated calls for the same type must return equal results.
	typ := reflect.TypeFor[simpleStruct]()
	first := inspectProperties(typ)
	second := inspectProperties(typ)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("non-deterministic: %v != %v", first, second)
	}
}
