package migration

import (
	"context"
	"os"
	"testing"

	"github.com/0x626f/pgxext"
	"github.com/0x626f/pgxext/repository"
)

// integrationDS returns a connected DataSource. Missing configuration skips a
// developer test run, but is a failure in the required integration matrix.
func integrationDS(t *testing.T) *pgxext.DataSource {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("PGXEXT_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("TEST_DATABASE_URL not set while integration tests are required")
		}
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	cfg := pgxext.NewConfig()
	if _, err := cfg.WithURL(url); err != nil {
		t.Fatalf("config: %v", err)
	}
	ds, err := pgxext.NewDataSource(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewDataSource: %v", err)
	}
	t.Cleanup(ds.Close)
	return ds
}

// isolate drops schema before and after the test, so each test owns it.
func isolate(t *testing.T, ds *pgxext.DataSource, schema string) {
	t.Helper()
	drop := func() {
		if _, err := ds.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Fatalf("drop schema %s: %v", schema, err)
		}
	}
	drop()
	t.Cleanup(drop)
}

type indexedEntity struct {
	repository.NoIndexes
	ID      int64   `db:"id" migrate:"pk"`
	Name    *string `db:"name"`
	Payload []byte  `db:"payload" migrate:"type:jsonb"`
	indexes []TableIndex
}

func (indexedEntity) Table() string                           { return "indexed" }
func (indexedEntity) Schema() string                          { return testSchema }
func (entity indexedEntity) Indexes() []repository.TableIndex { return entity.indexes }
