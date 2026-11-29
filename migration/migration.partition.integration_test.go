package migration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/0x626f/pgxext/repository"
)

type partitionedEntity struct {
	indexedEntity
	partition Partitioning
}

func (entity partitionedEntity) Partitioning() Partitioning { return entity.partition }

func TestPartitionsCreateParentIndexesAndRejectChanges(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	entity := partitionedEntity{
		indexedEntity: indexedEntity{indexes: []TableIndex{Index("name").Build()}},
		partition:     Partitioning{Method: Hash, Keys: []string{"id"}, Partitions: 4},
	}
	upTo(t, migrator, entity)
	if count := queryValue[int](t, ds, "SELECT count(*) FROM pg_inherits WHERE inhparent = '"+testSchema+".indexed'::regclass"); count != 4 {
		t.Fatalf("partitions = %d", count)
	}
	if count := queryValue[int](t, ds, "SELECT count(*) FROM pg_inherits WHERE inhparent = '"+testSchema+".indexed_name_idx'::regclass"); count != 4 {
		t.Fatalf("partition indexes = %d", count)
	}
	exec(t, ds, "INSERT INTO "+testSchema+".indexed (id, name) VALUES (1, 'a'), (2, 'b')")
	entity.partition.Partitions = 8
	if err := migrator.Up(t.Context(), nil, entity); !errors.Is(err, ErrPartitionChange) {
		t.Fatalf("error = %v", err)
	}
	if err := migrator.Up(t.Context(), nil, indexedEntity{}); !errors.Is(err, ErrPartitionChange) {
		t.Fatalf("unpartition error = %v", err)
	}
}

func TestPlacePreservesColumnsConstraintsIndexesAndPartitioning(t *testing.T) {
	ds := integrationDS(t)
	const schema = "pgxext_placement_test"
	isolate(t, ds, schema)
	entity := partitionedEntity{
		indexedEntity: indexedEntity{indexes: []TableIndex{Index("name").Build()}},
		partition:     Partitioning{Method: Hash, Keys: []string{"id"}, Partitions: 2},
	}
	migrator := NewMigrator(ds, WithLockKey("pgxext-placement"))
	placed := Place(Place(entity, "unused"), schema)
	upTo(t, migrator, placed)
	repository := repository.NewRepository[indexedEntity](ds, repository.WithSchema(schema))
	if _, err := repository.Insert().Set("id", 1).Set("name", "placed").Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count, err := repository.Select().Count(t.Context()); err != nil || count != 1 {
		t.Fatalf("placed count = %d, %v", count, err)
	}
	if migrator.lockKey != "pgxext-placement" {
		t.Fatalf("lock = %q", migrator.lockKey)
	}
}

func TestWithLockKeyUsesTheSelectedAdvisoryLock(t *testing.T) {
	ds := integrationDS(t)
	tx, err := ds.NewTransaction(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	const key = "pgxext-custom-migration-lock"
	if _, err := tx.Exec(t.Context(), "SELECT pg_advisory_xact_lock(hashtext($1))", key); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	migrator := NewMigrator(ds, WithLockKey(key))
	if _, err := migrator.PlanUp(ctx, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked PlanUp = %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan, err := migrator.PlanUp(t.Context(), nil)
	if err != nil || !plan.Empty() {
		t.Fatalf("unlocked plan = %s, %v", plan, err)
	}
}
