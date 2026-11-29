package migration

import (
	"slices"
	"testing"

	"github.com/0x626f/pgxext/repository"
)

const constraintSchema = "pgxext_constraint_test"

// owner is referenced by task through its composite key.
type owner struct {
	repository.NoIndexes
	Tenant string `db:"tenant" migrate:"pk"`
	ID     string `db:"id" migrate:"pk"`
	Name   string `db:"name"`
}

func (owner) Table() string  { return "owners" }
func (owner) Schema() string { return constraintSchema }

func (owner) Constraints() []Constraint {
	return []Constraint{Unique("tenant", "name")}
}

// task references owner by (tenant, owner_id) and checks two columns.
type task struct {
	repository.NoIndexes
	ID       int64  `db:"id" migrate:"identity;pk"`
	Tenant   string `db:"tenant"`
	OwnerID  string `db:"owner_id"`
	Low      int64  `db:"low"`
	High     int64  `db:"high"`
	Priority int32  `db:"priority" migrate:"default:0"`
}

func (task) Table() string  { return "tasks" }
func (task) Schema() string { return constraintSchema }

func (task) Constraints() []Constraint {
	return []Constraint{
		ForeignKey([]string{"tenant", "owner_id"}, "owners", []string{"tenant", "id"}).OnDelete("CASCADE"),
		Check("low <= high"),
	}
}

// taskRenamed renames owner_id to holder_id; its key must survive.
type taskRenamed struct {
	repository.NoIndexes
	ID       int64  `db:"id" migrate:"identity;pk"`
	Tenant   string `db:"tenant"`
	HolderID string `db:"holder_id" migrate:"was:owner_id"`
	Low      int64  `db:"low"`
	High     int64  `db:"high"`
	Priority int32  `db:"priority" migrate:"default:0"`
}

func (taskRenamed) Table() string  { return "tasks" }
func (taskRenamed) Schema() string { return constraintSchema }

func (taskRenamed) Constraints() []Constraint {
	return []Constraint{
		ForeignKey([]string{"tenant", "holder_id"}, "owners", []string{"tenant", "id"}).OnDelete("CASCADE"),
		Check("low <= high"),
	}
}

// taskUnconstrained no longer declares the table constraints.
type taskUnconstrained struct {
	repository.NoIndexes
	ID       int64  `db:"id" migrate:"identity;pk"`
	Tenant   string `db:"tenant"`
	HolderID string `db:"holder_id"`
	Low      int64  `db:"low"`
	High     int64  `db:"high"`
	Priority int32  `db:"priority" migrate:"default:0"`
}

func (taskUnconstrained) Table() string  { return "tasks" }
func (taskUnconstrained) Schema() string { return constraintSchema }

func constraintNames(t *testing.T, migrator *Migrator, table string) []string {
	t.Helper()
	ds := migrator.source
	rows, err := ds.Query(t.Context(), "SELECT conname::text FROM pg_constraint WHERE contype <> 'n' AND conrelid = $1::regclass ORDER BY conname", constraintSchema+"."+table)
	if err != nil {
		t.Fatalf("read constraints: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan constraint: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read constraints: %v", err)
	}
	return names
}

func TestUpCreatesAndEnforcesTableConstraints(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, constraintSchema)
	ctx := t.Context()
	migrator := NewMigrator(ds)

	if err := migrator.Up(ctx, nil, task{}, owner{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, task{}, owner{})

	owners := repository.NewRepository[owner](ds)
	tasks := repository.NewRepository[task](ds)
	if _, err := owners.Insert().Entity(&owner{Tenant: "a", ID: "1", Name: "alpha"}).Execute(ctx); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	if _, err := owners.Insert().Entity(&owner{Tenant: "a", ID: "2", Name: "alpha"}).Execute(ctx); err == nil {
		t.Fatal("insert accepted a duplicate (tenant, name)")
	}
	if _, err := tasks.Insert().Entity(&task{Tenant: "b", OwnerID: "1"}).Omit("id").Execute(ctx); err == nil {
		t.Fatal("insert accepted a task whose (tenant, owner_id) has no owner")
	}
	if _, err := tasks.Insert().Entity(&task{Tenant: "a", OwnerID: "1", Low: 2, High: 1}).Omit("id").Execute(ctx); err == nil {
		t.Fatal("insert accepted a task that violates low <= high")
	}
	if _, err := tasks.Insert().Entity(&task{Tenant: "a", OwnerID: "1", Low: 1, High: 2}).Omit("id").Execute(ctx); err != nil {
		t.Fatalf("insert task: %v", err)
	}
	if _, err := owners.Delete().Where("tenant", repository.Equals, "a").Execute(ctx); err != nil {
		t.Fatalf("delete owner: %v", err)
	}
	if count := queryValue[int](t, ds, "SELECT count(*) FROM "+constraintSchema+".tasks"); count != 0 {
		t.Fatalf("tasks after cascade = %d, want 0", count)
	}
}

func TestUpAdoptsTableConstraintsCreatedWithDefaultNames(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, constraintSchema)
	ctx := t.Context()
	// The tables as hand-written SQL creates them, with unnamed constraints
	// that PostgreSQL names by default.
	if _, err := ds.Exec(ctx, `CREATE SCHEMA `+constraintSchema+`;
CREATE TABLE `+constraintSchema+`.owners (tenant text NOT NULL, id text NOT NULL, name text NOT NULL, PRIMARY KEY (tenant, id), UNIQUE (tenant, name));
CREATE TABLE `+constraintSchema+`.tasks (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, tenant text NOT NULL, owner_id text NOT NULL, low bigint NOT NULL, high bigint NOT NULL, priority integer NOT NULL DEFAULT 0,
 FOREIGN KEY (tenant, owner_id) REFERENCES `+constraintSchema+`.owners (tenant, id) ON DELETE CASCADE, CHECK (low <= high));`); err != nil {
		t.Fatalf("create tables: %v", err)
	}
	requireSynchronized(t, NewMigrator(ds), owner{}, task{})
}

func TestUpKeepsTableConstraintsOnRenameAndDropsUndeclaredOnes(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, constraintSchema)
	ctx := t.Context()
	migrator := NewMigrator(ds)
	if err := migrator.Up(ctx, nil, owner{}, task{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, owner{}, task{})

	plan, err := migrator.PlanUp(ctx, nil, owner{}, taskRenamed{})
	if err != nil {
		t.Fatalf("PlanUp renamed: %v", err)
	}
	// The rename changes the key's name, so the key is replaced, never lost.
	if err := migrator.Up(ctx, nil, owner{}, taskRenamed{}); err != nil {
		t.Fatalf("Up renamed: %v\nplan:\n%s", err, plan)
	}
	requireSynchronized(t, migrator, owner{}, taskRenamed{})
	want := []string{"tasks_check", "tasks_pkey", "tasks_tenant_holder_id_fkey"}
	if names := constraintNames(t, migrator, "tasks"); !slices.Equal(names, want) {
		t.Fatalf("constraints after rename = %v, want %v", names, want)
	}

	if err := migrator.Up(ctx, nil, owner{}, taskUnconstrained{}); err != nil {
		t.Fatalf("Up unconstrained: %v", err)
	}
	requireSynchronized(t, migrator, owner{}, taskUnconstrained{})
	if names := constraintNames(t, migrator, "tasks"); !slices.Equal(names, []string{"tasks_pkey"}) {
		t.Fatalf("constraints after removal = %v, want [tasks_pkey]", names)
	}
}
