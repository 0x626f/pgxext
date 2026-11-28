package repository

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestExecutionRejectsMissingDataSourceAndInvalidTransactions(t *testing.T) {
	repo := NewRepository[testItem](nil)
	ctx := t.Context()
	if _, err := repo.Select().Execute(ctx); !errors.Is(err, ErrNilDataSource) {
		t.Fatalf("no data source: err = %v, want ErrNilDataSource", err)
	}
	if _, err := repo.Delete().Execute(ctx, nil); !errors.Is(err, ErrNilTransaction) {
		t.Fatalf("nil transaction: err = %v, want ErrNilTransaction", err)
	}
	if _, err := repo.Select().First(ctx, (*pointerTx)(nil)); !errors.Is(err, ErrNilTransaction) {
		t.Fatalf("typed nil transaction: err = %v, want ErrNilTransaction", err)
	}
	var first, second pgx.Tx = fakeTx{}, fakeTx{}
	if _, err := repo.Select().Count(ctx, first, second); !errors.Is(err, ErrMultipleTransactions) {
		t.Fatalf("two transactions: err = %v, want ErrMultipleTransactions", err)
	}
}

func TestExecutionRunsOnTheGivenTransaction(t *testing.T) {
	ds := integrationDS(t)
	setupDB(t, ds)
	ctx := t.Context()
	repo := NewRepository[testItem](ds)

	tx, err := ds.NewTransaction(ctx)
	if err != nil {
		t.Fatalf("NewTransaction: %v", err)
	}
	if _, err := repo.Insert().Set("name", "inside").Execute(ctx, tx); err != nil {
		t.Fatalf("Insert in tx: %v", err)
	}
	inside, err := repo.Select().Count(ctx, tx)
	if err != nil || inside != 1 {
		t.Fatalf("count in tx = %d, %v; want 1", inside, err)
	}
	outside, err := repo.Select().Count(ctx)
	if err != nil || outside != 0 {
		t.Fatalf("count outside tx = %d, %v; want 0", outside, err)
	}
	if exists, err := repo.Select().Where("name", Equals, "inside").Exists(ctx, tx); err != nil || !exists {
		t.Fatalf("exists in tx = %v, %v; want true", exists, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if after, err := repo.Select().Count(ctx); err != nil || after != 0 {
		t.Fatalf("count after rollback = %d, %v; want 0", after, err)
	}
}

func TestOneAndCollectOneReportNotFoundAndMultipleRows(t *testing.T) {
	ds := integrationDS(t)
	setupDB(t, ds)
	ctx := t.Context()
	repo := NewRepository[testItem](ds)

	if _, err := repo.Select().One(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("One on empty table: err = %v, want ErrNotFound", err)
	}
	insertItem(t, ds, "a", 1, "x")
	insertItem(t, ds, "b", 2, "x")
	if _, err := repo.Select().One(ctx); !errors.Is(err, ErrMultipleRows) {
		t.Fatalf("One on two rows: err = %v, want ErrMultipleRows", err)
	}
	item, err := repo.Select().Where("name", Equals, "a").One(ctx)
	if err != nil || item.Name != "a" {
		t.Fatalf("One = %+v, %v; want name a", item, err)
	}

	type view struct {
		ID       int    `db:"id"`
		Name     string `db:"name"`
		Score    int    `db:"score"`
		Category string `db:"category"`
	}
	views, err := Collect[view](ctx, repo.Select().Where("score", GreaterOrEqual, Raw("?", 2)))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(views) != 1 || views[0].Name != "b" {
		t.Fatalf("Collect = %+v, want only b", views)
	}
	if _, err := CollectOne[view](ctx, repo.Select().Where("name", Equals, "missing")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CollectOne: err = %v, want ErrNotFound", err)
	}
}

// fakeTx satisfies pgx.Tx for tests that never reach the database.
type fakeTx struct{ pgx.Tx }

// pointerTx is a pgx.Tx implemented on a pointer, for typed nil transactions.
type pointerTx struct{ pgx.Tx }
