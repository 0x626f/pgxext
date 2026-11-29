package migration

import (
	"slices"
	"strings"
	"testing"

	"github.com/0x626f/pgxext/repository"
)

func TestIndexesCreateKeepAdoptReplaceAndDrop(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	entity := indexedEntity{indexes: []TableIndex{Index("name").Build()}}
	upTo(t, migrator, entity)
	oid := queryValue[uint32](t, ds, "SELECT '"+testSchema+".indexed_name_idx'::regclass::oid")
	upTo(t, migrator, indexedEntity{})
	exec(t, ds, "CREATE INDEX indexed_name_idx ON "+testSchema+".indexed (name)")
	oid = queryValue[uint32](t, ds, "SELECT '"+testSchema+".indexed_name_idx'::regclass::oid")
	plan, err := migrator.PlanUp(t.Context(), nil, entity)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Statements()) != 1 || !strings.HasPrefix(plan.Statements()[0], "COMMENT ON INDEX") {
		t.Fatalf("adoption plan = %s", plan)
	}
	upTo(t, migrator, entity)
	if current := queryValue[uint32](t, ds, "SELECT '"+testSchema+".indexed_name_idx'::regclass::oid"); current != oid {
		t.Fatalf("adoption rebuilt index: %d -> %d", oid, current)
	}
	entity.indexes = []TableIndex{Index(Key("name").Desc()).Named("indexed_name_idx").Build()}
	upTo(t, migrator, entity)
	if current := queryValue[uint32](t, ds, "SELECT '"+testSchema+".indexed_name_idx'::regclass::oid"); current == oid {
		t.Fatal("changed index was kept")
	}
	upTo(t, migrator, indexedEntity{})
	if queryValue[bool](t, ds, "SELECT to_regclass('"+testSchema+".indexed_name_idx') IS NOT NULL") {
		t.Fatal("undeclared index was kept")
	}
	// An unrelated handmade definition is replaced rather than adopted.
	exec(t, ds, "CREATE INDEX indexed_name_idx ON "+testSchema+".indexed (id)")
	upTo(t, migrator, indexedEntity{indexes: []TableIndex{Index("name").Build()}})
	definition := queryValue[string](t, ds, "SELECT pg_get_indexdef('"+testSchema+".indexed_name_idx'::regclass)")
	if !strings.HasSuffix(definition, "(name)") {
		t.Fatalf("definition = %s", definition)
	}
}

func TestIndexesSupportPostgresDefinitionsAndLongNames(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	entity := indexedEntity{indexes: []TableIndex{
		Index("name").Where("id > 0").Named("partial").Build(),
		UniqueIndex("name").Where("id < 0").Named("unique_partial").Build(),
		Index(Expression("lower(name)")).Named("expression").Build(),
		Index(Key("payload").Ops("jsonb_path_ops")).Using(GIN).Named("payload_gin").Build(),
		Index(Key("name").Desc().NullsFirst().Collate("pg_catalog.C")).Named("ordered").Build(),
		Index(Key("name").NullsLast()).Include("id").With("fillfactor", "80").Named("covering").Build(),
		UniqueIndex("name").NullsNotDistinct().Named("nulls_equal").Build(),
	}}
	migrator := NewMigrator(ds)
	upTo(t, migrator, entity)
	for _, index := range entity.indexes {
		definition := queryValue[string](t, ds, "SELECT pg_get_indexdef($1::regclass)", testSchema+"."+index.Name)
		if !strings.Contains(definition, " ON "+testSchema+".indexed ") {
			t.Fatalf("definition = %s", definition)
		}
	}
	long := strings.Repeat("column_", 12)
	name := indexName(strings.Repeat("table_", 12), TableIndex{Keys: []IndexKey{{Column: long}}})
	constraint := constraintName(strings.Repeat("table_", 12), long, "key")
	if len(name) != 63 || len(constraint) != 63 || name != indexName(strings.Repeat("table_", 12), TableIndex{Keys: []IndexKey{{Column: long}}}) {
		t.Fatalf("truncated names = %q, %q", name, constraint)
	}
	if name == indexName(strings.Repeat("table_", 12), TableIndex{Keys: []IndexKey{{Column: long + "x"}}}) {
		t.Fatal("truncated names collide")
	}
	// Several valid short identifiers together exceed PostgreSQL's limit.
	entity.indexes = []TableIndex{Index("name", "id", "name", "id", "name", "id", "name", "id", "name", "id", "name", "id", "name", "id").Build()}
	upTo(t, migrator, entity)
	if !slices.ContainsFunc(entity.indexes, func(index TableIndex) bool { return len(indexName(entity.Table(), index)) == 63 }) {
		t.Fatal("test did not exercise truncation")
	}
}

// indexedChild references a secondary unique index rather than a constraint.
type indexedChild struct {
	repository.NoIndexes
	Name string `db:"name" migrate:"references:pgxext_migration_test.indexed(name)"`
}

func (indexedChild) Table() string  { return "indexed_children" }
func (indexedChild) Schema() string { return testSchema }

func TestIndexesRestoreForeignKeysAfterReplacement(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	parent := indexedEntity{indexes: []TableIndex{UniqueIndex("name").Build()}}
	upTo(t, migrator, parent, indexedChild{})
	// Keep an outside FK as well as one managed by this run.
	exec(t, ds, "CREATE TABLE "+testSchema+".outside_indexed_children (name text REFERENCES "+testSchema+".indexed(name))")
	parent.indexes = []TableIndex{UniqueIndex(Key("name").Desc()).Build()}
	upTo(t, migrator, parent, indexedChild{})
	if count := queryValue[int](t, ds, "SELECT count(*) FROM pg_constraint WHERE confrelid = '"+testSchema+".indexed'::regclass AND contype = 'f'"); count != 2 {
		t.Fatalf("restored foreign keys = %d", count)
	}
}
