package repository

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestExpressionRenderRenumbersPlaceholdersAfterExistingArguments(t *testing.T) {
	args := []any{"existing"}
	sql, err := Raw("COALESCE(?, ?) || '?' || \"a?\" ?? ?", 1, 2, 3).render(&args)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if want := `COALESCE($2, $3) || '?' || "a?" ? $4`; sql != want {
		t.Fatalf("sql = %q, want %q", sql, want)
	}
	if want := []any{"existing", 1, 2, 3}; !slices.Equal(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
}

func TestExpressionRenderKeepsEscapedQuotesInsideLiterals(t *testing.T) {
	var args []any
	sql, err := Raw("'it''s ?' = ?", "value").render(&args)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if want := "'it''s ?' = $1"; sql != want {
		t.Fatalf("sql = %q, want %q", sql, want)
	}
}

func TestExpressionRenderRejectsPlaceholderMismatch(t *testing.T) {
	for name, expression := range map[string]Expression{
		"more placeholders": Raw("? + ?", 1),
		"more arguments":    Raw("?", 1, 2),
		"invalid cast":      Cast(1, "uuid; DROP TABLE x"),
		"cast injection":    Cast(1, "int) OR (true"),
		"word injection":    Cast(1, "int or true"),
		"union injection":   Any([]int{1}, "text union select passwd from pg_shadow"),
		"invalid any":       Any([]int{1}, ""),
		"invalid excluded":  Excluded("a.b"),
	} {
		t.Run(name, func(t *testing.T) {
			var args []any
			if _, err := expression.render(&args); !errors.Is(err, ErrInvalidExpression) {
				t.Fatalf("err = %v, want ErrInvalidExpression", err)
			}
		})
	}
}

func TestExpressionHelpersRenderTheirSQL(t *testing.T) {
	for name, test := range map[string]struct {
		expression Expression
		want       string
	}{
		"cast":     {Cast("id", "uuid"), "$1::uuid"},
		"any":      {Any([]string{"a"}, "text[]"), "ANY($1::text[])"},
		"typed":    {Cast(1, "numeric(78, 0)"), "$1::numeric(78, 0)"},
		"time":     {Cast("x", "timestamp(3) with time zone"), "$1::timestamp(3) with time zone"},
		"array":    {Any([]string{"a"}, "app.status[]"), "ANY($1::app.status[])"},
		"double":   {Cast(1, "double precision"), "$1::double precision"},
		"varying":  {Cast("a", "character varying(10)[]"), "$1::character varying(10)[]"},
		"interval": {Cast("1 day", "interval day to second(3)"), "$1::interval day to second(3)"},
		"bits":     {Cast("1", "bit varying(8)"), "$1::bit varying(8)"},
		"excluded": {Excluded("name"), "EXCLUDED.name"},
		"raw":      {Raw("NOW()"), "NOW()"},
	} {
		t.Run(name, func(t *testing.T) {
			var args []any
			sql, err := test.expression.render(&args)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if sql != test.want {
				t.Fatalf("sql = %q, want %q", sql, test.want)
			}
		})
	}
}

func TestStatementsBindExpressionsInWhereSetAndCTEs(t *testing.T) {
	repo := NewRepository[testItem](nil)
	for name, test := range map[string]struct {
		statement Statement
		sql       string
		args      []any
	}{
		"select": {
			repo.Select().
				With("wanted", "SELECT unnest(?::int[]) AS id", []int{1, 2}).
				Where("name", Equals, "a").
				Where("id", Equals, Any([]int{1, 2}, "int[]")).
				Where("score", Greater, Raw("? * 2", 5)),
			"WITH wanted AS (SELECT unnest($1::int[]) AS id) SELECT id, name, score, category FROM test_repo_items" +
				" WHERE name = $2 AND id = ANY($3::int[]) AND score > $4 * 2",
			[]any{[]int{1, 2}, "a", []int{1, 2}, 5},
		},
		"verbatim cte": {
			repo.Select().With("tagged", "SELECT data ? 'key' FROM tags"),
			"WITH tagged AS (SELECT data ? 'key' FROM tags) SELECT id, name, score, category FROM test_repo_items",
			nil,
		},
		"insert": {
			repo.Insert().Set("name", "a").Set("score", Raw("? + 1", 1)),
			"INSERT INTO test_repo_items (name, score) VALUES ($1, $2 + 1)",
			[]any{"a", 1},
		},
		"update": {
			repo.Update().
				With("source", "SELECT ? AS score", 7).
				Set("score", Raw("(SELECT score FROM source)")).
				Set("name", "b").
				Where("id", In, 1, Cast("2", "int")),
			"WITH source AS (SELECT $1 AS score) UPDATE test_repo_items SET score = (SELECT score FROM source), name = $2" +
				" WHERE id IN ($3, $4::int)",
			[]any{7, "b", 1, "2"},
		},
		"delete": {
			repo.Delete().Where("id", Equals, Cast("1", "int")),
			"DELETE FROM test_repo_items WHERE id = $1::int",
			[]any{"1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sql, args, err := test.statement.Build()
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if sql != test.sql {
				t.Fatalf("sql = %q\nwant  %q", sql, test.sql)
			}
			if len(args) != len(test.args) {
				t.Fatalf("args = %v, want %v", args, test.args)
			}
		})
	}
}

func TestStatementsValidateExcludedProperties(t *testing.T) {
	repo := NewRepository[testItem](nil)
	if _, _, err := repo.Update().Set("name", Excluded("missing")).Build(); err == nil {
		t.Fatal("Build accepted an unknown excluded property")
	}
}

func TestSelectExpressionProjectionAndOrderingKeepArgumentOrder(t *testing.T) {
	repository := NewRepository[testItem](nil)
	query := repository.Select().Expressions().ColumnExpression("total", Raw("count(*) + ?", 1)).
		Where("category", Equals, "active").OrderByExpression(Raw("max(score) + ?", 2), ASCNullsLast)
	sql, args, err := query.Build()
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT count(*) + $1 AS total FROM test_repo_items WHERE category = $2 ORDER BY max(score) + $3 ASC NULLS LAST"
	if sql != want || !slices.Equal(args, []any{1, "active", 2}) {
		t.Fatalf("Build = %s, %v; want %s", sql, args, want)
	}
	if _, _, err := repository.Select().Expressions().Build(); err == nil {
		t.Fatal("empty expression projection succeeded")
	}
}

func TestReturningExpressionsBindAfterAssignmentsAndPredicates(t *testing.T) {
	repository := NewRepository[testItem](nil)
	for _, query := range []Statement{
		repository.Insert().Set("name", "insert").ReturningExpression("value", Raw("name || ?", "!")),
		repository.Update().Set("name", "update").Where("id", Equals, 1).ReturningExpression("value", Raw("name || ?", "!")),
		repository.Delete().Where("id", Equals, 1).ReturningExpression("value", Raw("name || ?", "!")),
	} {
		sql, args, err := query.Build()
		if err != nil {
			t.Fatal(err)
		}
		if args[len(args)-1] != "!" || !strings.HasSuffix(sql, fmt.Sprintf(" RETURNING name || $%d AS value", len(args))) {
			t.Fatalf("returning bind order = %s, %v", sql, args)
		}
	}
	if _, _, err := repository.Update().Set("name", "x").ReturningExpression("invalid alias", Raw("name")).Build(); err == nil {
		t.Fatal("invalid returning alias succeeded")
	}
	if _, _, err := repository.Select().OrderByExpression(Excluded("missing"), ASC).Build(); err == nil {
		t.Fatal("invalid expression column succeeded")
	}
}
