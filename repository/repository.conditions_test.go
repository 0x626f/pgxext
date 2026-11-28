package repository

import (
	"slices"
	"testing"
)

func TestWhereGroupsAndExpressionsRenderNestedConditions(t *testing.T) {
	repo := NewRepository[testItem](nil)
	sql, args, err := repo.Select().
		Where("category", Equals, "eng").
		WhereGroup(func(group *Conditions) {
			group.WhereGroup(func(ready *Conditions) {
				ready.Where("name", Equals, "a").Where("score", Greater, 1)
			}).OrWhereGroup(func(claimed *Conditions) {
				claimed.Where("name", Equals, "b").WhereExpression(Raw("score <= ?", 9))
			})
		}).
		OrWhereExpression(Raw("id = ?", 3)).
		Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := "SELECT id, name, score, category FROM test_repo_items WHERE category = $1 AND" +
		" ((((name = $2 AND score > $3) OR (name = $4 AND (score <= $5)))) OR (id = $6))"
	if sql != want {
		t.Fatalf("sql = %q\nwant  %q", sql, want)
	}
	if wantArgs := []any{"eng", "a", 1, "b", 9, 3}; !slices.Equal(args, wantArgs) {
		t.Fatalf("args = %v, want %v", args, wantArgs)
	}
}

func TestWhereGroupsValidatePropertiesAndRejectEmptyGroups(t *testing.T) {
	repo := NewRepository[testItem](nil)
	if _, _, err := repo.Select().WhereGroup(func(group *Conditions) {
		group.Where("missing", Equals, 1)
	}).Build(); err == nil {
		t.Fatal("Build accepted an unknown property inside a group")
	}
	if _, _, err := repo.Delete().WhereGroup(func(*Conditions) {}).Build(); err == nil {
		t.Fatal("Build accepted an empty group")
	}
	sql, _, err := repo.Update().Set("name", "x").OrWhereGroup(func(group *Conditions) {
		group.Where("id", Equals, 1).OrWhere("id", Equals, 2)
	}).Build()
	if want := "UPDATE test_repo_items SET name = $1 WHERE ((id = $2 OR id = $3))"; err != nil || sql != want {
		t.Fatalf("Build = %q, %v; want %q", sql, err, want)
	}
}
