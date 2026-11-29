package pgxtest

import (
	"os"
	"testing"

	"github.com/0x626f/pgxext"
)

func TestDatabaseCreatesAndDropsAnIsolatedDatabase(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	config, err := pgxext.NewConfig().WithURL(url)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	admin, err := pgxext.NewDataSource(t.Context(), config)
	if err != nil {
		t.Fatal("connect admin database failed")
	}
	defer admin.Close()
	var name string
	t.Run("isolated", func(t *testing.T) {
		source := Database(t, url)
		name = source.Config().ConnConfig.Database
		if name == config.ConnConfig.Database {
			t.Fatal("database is not isolated")
		}
		if _, err := source.Exec(t.Context(), "CREATE TABLE isolated (id int)"); err != nil {
			t.Fatal(err)
		}
	})
	var exists bool
	row, err := admin.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", name)
	if err == nil {
		err = row.Scan(&exists)
	}
	if err != nil || exists {
		t.Fatalf("database remains after cleanup: %t, %v", exists, err)
	}
}

func TestDatabaseSkipsAnEmptyURL(t *testing.T) {
	t.Run("empty URL", func(t *testing.T) { Database(t, ""); t.Fatal("empty URL did not skip") })
}
