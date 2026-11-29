package repository

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSelectOrdersExpressionsAndProjectsOnlyAggregates(t *testing.T) {
	repository, tx := builderTransaction(t)
	if _, err := repository.Insert().Omit("id").Entities(
		&builderEntity{Name: "a", Score: new(int64(1)), Active: true},
		&builderEntity{Name: "b", Score: new(int64(2)), Active: true},
		&builderEntity{Name: "c", Active: true},
	).Execute(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		sort  SortOption
		names []string
	}{
		{ASCNullsFirst, []string{"c", "a", "b"}}, {ASCNullsLast, []string{"a", "b", "c"}},
		{DESCNullsFirst, []string{"c", "b", "a"}}, {DESCNullsLast, []string{"b", "a", "c"}},
	} {
		for _, expression := range []bool{false, true} {
			query := repository.Select()
			if expression {
				query.OrderByExpression(Raw("score + ?", 0), test.sort)
			} else {
				query.OrderBy("score", test.sort)
			}
			rows, err := query.Execute(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			names := make([]string, len(rows))
			for index, row := range rows {
				names[index] = row.Name
			}
			if !slices.Equal(names, test.names) {
				t.Fatalf("sort %s: %v, want %v", test.sort, names, test.names)
			}
		}
	}
	type aggregate struct {
		Count int64 `db:"count"`
		Sum   int64 `db:"sum"`
	}
	result, err := CollectOne[aggregate](t.Context(), repository.Select().Expressions().ColumnExpression("count", Raw("count(*)")).ColumnExpression("sum", Raw("sum(score)")), tx)
	if err != nil || result.Count != 3 || result.Sum != 3 {
		t.Fatalf("aggregate = %+v, %v", result, err)
	}
}

func TestPartialConflictAndReturningExpressions(t *testing.T) {
	repository, tx := builderTransaction(t)
	type result struct {
		Value string `db:"value"`
	}
	insert := repository.Insert().Set("name", "a").Set("active", true).
		OnConflict("name").Where(Raw("active")).DoUpdate(func(update *ConflictUpdate) { update.Set("score", 7) }).
		ReturningExpression("value", Raw("name || ?", "!"))
	for range 2 {
		row, err := CollectOne[result](t.Context(), insert, tx)
		if err != nil || row.Value != "a!" {
			t.Fatalf("insert expression = %+v, %v", row, err)
		}
	}
	row, err := CollectOne[result](t.Context(), repository.Update().Set("name", "b").Where("name", Equals, "a").ReturningExpression("value", Raw("name || ?", "?")), tx)
	if err != nil || row.Value != "b?" {
		t.Fatalf("update expression = %+v, %v", row, err)
	}
	row, err = CollectOne[result](t.Context(), repository.Delete().Where("name", Equals, "b").ReturningExpression("value", Raw("name || ?", ".")), tx)
	if err != nil || row.Value != "b." {
		t.Fatalf("delete expression = %+v, %v", row, err)
	}
}

func TestQueueBuildsStatementsAndReadsBatchResults(t *testing.T) {
	repository, tx := builderTransaction(t)
	batch := &pgx.Batch{}
	if _, err := Queue(batch, repository.Insert().Set("name", "batch").Set("active", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := Queue(batch, repository.Select().Columns("name").Where("name", Equals, "batch")); err != nil {
		t.Fatal(err)
	}
	results := tx.SendBatch(t.Context(), batch)
	defer func() { _ = results.Close() }()
	if tag, err := results.Exec(); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("insert batch = %v, %v", tag, err)
	}
	var name string
	if err := results.QueryRow().Scan(&name); err != nil || name != "batch" {
		t.Fatalf("select batch = %q, %v", name, err)
	}
	if err := results.Close(); err != nil {
		t.Fatal(err)
	}
}
