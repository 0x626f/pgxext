// Package pgxtest creates isolated PostgreSQL databases for integration tests.
package pgxtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/0x626f/pgxext"
	"github.com/jackc/pgx/v5"
)

// Database creates a database using url's credentials. The role needs CREATEDB.
// Cleanup closes the pool before forcibly dropping the database. An empty URL
// skips the test. Connection errors never include the potentially secret URL.
func Database(t testing.TB, url string) *pgxext.DataSource {
	t.Helper()
	if url == "" {
		t.Skip("database URL is empty; set TEST_DATABASE_URL")
	}
	config, err := pgxext.NewConfig().WithURL(url)
	if err != nil {
		t.Fatal("pgxtest: invalid database URL")
	}
	admin, err := pgx.ConnectConfig(t.Context(), config.ConnConfig.Copy())
	if err != nil {
		t.Fatal("pgxtest: connect admin database failed")
	}
	t.Cleanup(func() { _ = admin.Close(context.WithoutCancel(t.Context())) })
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal("pgxtest: random database name failed")
	}
	name := "pgxext_test_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		_ = admin.Close(context.WithoutCancel(t.Context()))
		t.Fatalf("pgxtest: create database: %v", err)
	}
	var source *pgxext.DataSource
	t.Cleanup(func() {
		if source != nil {
			source.Close()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("pgxtest: drop database: %v", err)
		}
	})
	source, err = pgxext.NewDataSource(t.Context(), config.WithDatabase(name))
	if err != nil {
		t.Fatal("pgxtest: connect isolated database failed")
	}
	if err := source.Probe(t.Context()); err != nil {
		t.Fatal("pgxtest: probe isolated database failed")
	}
	return source
}
