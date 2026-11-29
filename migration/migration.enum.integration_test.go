package migration

import (
	"errors"
	"slices"
	"testing"

	"github.com/0x626f/pgxext/repository"
)

type typedEntity struct {
	repository.NoIndexes
	ID    int64  `db:"id" migrate:"pk"`
	State string `db:"state" migrate:"type:pgxext_migration_test.shared_state;default:'C'"`
}

func (typedEntity) Table() string  { return "typed" }
func (typedEntity) Schema() string { return testSchema }

func upTypes(t *testing.T, migrator *Migrator, types []IType, entities ...repository.IEntity) {
	t.Helper()
	if err := migrator.Up(t.Context(), types, entities...); err != nil {
		t.Fatal(err)
	}
	plan, err := migrator.PlanUp(t.Context(), types, entities...)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Empty() {
		t.Fatalf("second plan = %s", plan)
	}
}

func TestTypesMergeKeepLabelsAndCommitBeforeColumnDefaults(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTypes(t, migrator, []IType{Enum(testSchema+".shared_state", "A", "EXTRA", "D")})
	types := []IType{Enum(testSchema+".shared_state", "A", "B"), Enum(testSchema+".shared_state", "B", "C", "D")}
	plan, err := migrator.PlanUp(t.Context(), types, typedEntity{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Empty() {
		t.Fatal("missing types and table plan")
	}
	labels := queryValue[[]string](t, ds, "SELECT array_agg(enumlabel ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = to_regtype($1)", testSchema+".shared_state")
	if !slices.Equal(labels, []string{"A", "EXTRA", "D"}) {
		t.Fatalf("plan changed labels: %v", labels)
	}
	upTypes(t, migrator, types, typedEntity{})
	exec(t, ds, "INSERT INTO "+testSchema+".typed (id) VALUES (1)")
	if state := queryValue[string](t, ds, "SELECT state FROM "+testSchema+".typed"); state != "C" {
		t.Fatalf("default = %s", state)
	}
	labels = queryValue[[]string](t, ds, "SELECT array_agg(enumlabel ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = to_regtype($1)", testSchema+".shared_state")
	if !slices.Equal(labels, []string{"A", "B", "C", "EXTRA", "D"}) {
		t.Fatalf("labels = %v", labels)
	}
	strict := NewMigrator(ds, WithStrictTypes())
	upTypes(t, strict, types, typedEntity{})
	labels = queryValue[[]string](t, ds, "SELECT array_agg(enumlabel ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = to_regtype($1)", testSchema+".shared_state")
	if !slices.Equal(labels, []string{"A", "B", "C", "D"}) {
		t.Fatalf("strict labels = %v", labels)
	}
	if err := migrator.Down(t.Context(), types, typedEntity{}); err != nil {
		t.Fatal(err)
	}
	if queryValue[bool](t, ds, "SELECT to_regtype('"+testSchema+".shared_state') IS NOT NULL") {
		t.Fatal("Down kept unused declared type")
	}
}

func TestTypesRejectUndeclaredNamesAndKeepUsedTypesOnDown(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	if err := migrator.Up(t.Context(), nil, typedEntity{}); !errors.Is(err, ErrUndeclaredType) {
		t.Fatalf("error = %v, want ErrUndeclaredType", err)
	}
	types := []IType{Enum(testSchema+".shared_state", "C")}
	upTypes(t, migrator, types, typedEntity{})
	exec(t, ds, "CREATE TABLE "+testSchema+".external (state "+testSchema+".shared_state)")
	plan, err := migrator.PlanDown(t.Context(), types, typedEntity{})
	if err != nil || plan.Empty() {
		t.Fatalf("PlanDown = %s, %v", plan, err)
	}
	if err := migrator.Down(t.Context(), types, typedEntity{}); err != nil {
		t.Fatal(err)
	}
	if !queryValue[bool](t, ds, "SELECT to_regtype('"+testSchema+".shared_state') IS NOT NULL") {
		t.Fatal("Down dropped type used outside run")
	}
}

type enumIndexedEntity struct{ typedEntity }

func (enumIndexedEntity) Indexes() []repository.TableIndex {
	return []TableIndex{Index("state").Where("state = 'C'").Build()}
}

func TestTypePlansPreserveExistingPartialIndexesAndOutsideColumns(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	types := []IType{Enum(testSchema+".shared_state", "C")}
	upTypes(t, migrator, types, enumIndexedEntity{})
	exec(t, ds, "INSERT INTO "+testSchema+".typed (id) VALUES (1); CREATE TABLE "+testSchema+".outside_types (state "+testSchema+".shared_state)")
	oid := queryValue[uint32](t, ds, "SELECT '"+testSchema+".typed_state_idx'::regclass::oid")
	types = []IType{Enum(testSchema+".shared_state", "C", "D")}
	plan, err := migrator.PlanUp(t.Context(), types, enumIndexedEntity{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Statements()) != 1 {
		t.Fatalf("type-only plan = %s", plan)
	}
	if current := queryValue[uint32](t, ds, "SELECT '"+testSchema+".typed_state_idx'::regclass::oid"); current != oid {
		t.Fatal("plan rebuilt live index")
	}
	upTypes(t, migrator, types, enumIndexedEntity{})
}
