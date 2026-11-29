package repository

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestInsertChunksAtomicallyWithAndWithoutCallerTransaction(t *testing.T) {
	source := integrationDS(t)
	// Keep Table unqualified, as required by IEntity, and select the schema
	// through the repository option.
	repository := NewRepository[builderEntity](source, WithSchema("pgxext_chunk_test"))
	if _, err := source.Exec(t.Context(), "CREATE SCHEMA pgxext_chunk_test; CREATE TABLE pgxext_chunk_test.builder_rows (id bigint PRIMARY KEY, name text, score bigint, active boolean)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = source.Exec(context.WithoutCancel(t.Context()), "DROP SCHEMA pgxext_chunk_test CASCADE")
	})
	entities := make([]*builderEntity, 18000)
	for index := range entities {
		entities[index] = &builderEntity{ID: int64(index), Name: fmt.Sprintf("row%d", index), Active: true}
	}
	for _, callerTransaction := range []bool{false, true} {
		t.Run(fmt.Sprintf("caller transaction %t", callerTransaction), func(t *testing.T) {
			if _, err := source.Exec(t.Context(), "TRUNCATE pgxext_chunk_test.builder_rows"); err != nil {
				t.Fatal(err)
			}
			query := repository.Insert().Entities(entities...)
			var affected int64
			var err error
			if callerTransaction {
				err = source.Transact(t.Context(), func(tx pgx.Tx) error { affected, err = query.Execute(t.Context(), tx); return err })
			} else {
				affected, err = query.Execute(t.Context())
			}
			if err != nil || affected != int64(len(entities)) {
				t.Fatalf("insert = %d, %v", affected, err)
			}
			if count, err := repository.Select().Count(t.Context()); err != nil || count != int64(len(entities)) {
				t.Fatalf("count = %d, %v", count, err)
			}
		})
	}
	if _, err := source.Exec(t.Context(), "TRUNCATE pgxext_chunk_test.builder_rows"); err != nil {
		t.Fatal(err)
	}
	entities[len(entities)-1].ID = 0
	if _, err := repository.Insert().Entities(entities...).Execute(t.Context()); err == nil {
		t.Fatal("duplicate key succeeded")
	}
	if count, err := repository.Select().Count(t.Context()); err != nil || count != 0 {
		t.Fatalf("failed chunk leaked rows: %d, %v", count, err)
	}
	entities[len(entities)-1].ID = int64(len(entities) - 1)
	rows, err := repository.Insert().Entities(entities...).Returning("id").All(t.Context())
	if err != nil || len(rows) != len(entities) {
		t.Fatalf("chunk returning = %d, %v", len(rows), err)
	}
}
