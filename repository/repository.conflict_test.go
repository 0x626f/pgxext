package repository

import (
	"context"
	"errors"
	"testing"
)

func TestInsertBuildsConflictActions(t *testing.T) {
	repo := NewRepository[testItem](nil)
	for name, test := range map[string]struct {
		query *InsertQuery[testItem]
		want  string
	}{
		"do nothing on any constraint": {
			repo.Insert().Set("name", "a").DoNothing(),
			"INSERT INTO test_repo_items (name) VALUES ($1) ON CONFLICT DO NOTHING",
		},
		"do nothing on columns": {
			repo.Insert().Set("name", "a").OnConflict("name").DoNothing().Returning("id"),
			"INSERT INTO test_repo_items (name) VALUES ($1) ON CONFLICT (name) DO NOTHING RETURNING id",
		},
		"do update": {
			repo.Insert().Set("name", "a").Set("score", 1).
				OnConflict("name").
				DoUpdate(func(update *ConflictUpdate) {
					update.SetExcluded("score").
						Set("category", Raw("COALESCE(EXCLUDED.category, ?)", "none")).
						WhereExpression(Raw("test_repo_items.score < EXCLUDED.score"))
				}),
			"INSERT INTO test_repo_items (name, score) VALUES ($1, $2) ON CONFLICT (name) DO UPDATE" +
				" SET score = EXCLUDED.score, category = COALESCE(EXCLUDED.category, $3) WHERE (test_repo_items.score < EXCLUDED.score)",
		},
		"on constraint": {
			repo.Insert().Set("name", "a").OnConstraint("items_name_key").DoUpdate(func(update *ConflictUpdate) {
				update.Set("score", Raw("test_repo_items.score + 1"))
			}),
			"INSERT INTO test_repo_items (name) VALUES ($1) ON CONFLICT ON CONSTRAINT items_name_key DO UPDATE SET score = test_repo_items.score + 1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			sql, _, err := test.query.Build()
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if sql != test.want {
				t.Fatalf("sql = %q\nwant  %q", sql, test.want)
			}
		})
	}
}

func TestInsertRejectsIncompleteOrConflictingConflictClauses(t *testing.T) {
	repo := NewRepository[testItem](nil)
	for name, query := range map[string]*InsertQuery[testItem]{
		"target without action":   repo.Insert().Set("name", "a").OnConflict("name"),
		"update without target":   repo.Insert().Set("name", "a").DoUpdate(func(update *ConflictUpdate) { update.SetExcluded("name") }),
		"update without sets":     repo.Insert().Set("name", "a").OnConflict("name").DoUpdate(nil),
		"unknown target":          repo.Insert().Set("name", "a").OnConflict("missing").DoNothing(),
		"unknown excluded":        repo.Insert().Set("name", "a").OnConflict("name").DoUpdate(func(update *ConflictUpdate) { update.SetExcluded("missing") }),
		"invalid constraint":      repo.Insert().Set("name", "a").OnConstraint("a b").DoNothing(),
		"mixed UpdateOnConflict":  repo.Insert().Set("name", "a").UpdateOnConflict([]Property{"name"}, "score").DoNothing(),
		"unknown where in update": repo.Insert().Set("name", "a").OnConflict("name").DoUpdate(func(update *ConflictUpdate) { update.SetExcluded("name").Where("missing", Equals, 1) }),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := query.Build(); err == nil {
				t.Fatal("Build accepted the query")
			}
		})
	}
}

func TestInsertConflictActionsAgainstPostgres(t *testing.T) {
	ds := integrationDS(t)
	setupDB(t, ds)
	ctx := t.Context()
	if _, err := ds.Exec(ctx, "CREATE UNIQUE INDEX IF NOT EXISTS test_repo_items_name_key ON test_repo_items (name)"); err != nil {
		t.Fatalf("create index: %v", err)
	}
	t.Cleanup(func() {
		if _, err := ds.Exec(context.Background(), "DROP INDEX IF EXISTS test_repo_items_name_key"); err != nil {
			t.Errorf("drop index: %v", err)
		}
	})
	repo := NewRepository[testItem](ds)

	first, err := repo.Insert().Set("name", "a").Set("score", 1).Returning().One(ctx)
	if err != nil || first.ID == 0 || first.Score != 1 {
		t.Fatalf("insert = %+v, %v", first, err)
	}
	if _, err := repo.Insert().Set("name", "a").OnConflict("name").DoNothing().One(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("do nothing: err = %v, want ErrNotFound", err)
	}
	updated, err := repo.Insert().Set("name", "a").Set("score", 5).
		OnConflict("name").
		DoUpdate(func(update *ConflictUpdate) { update.SetExcluded("score") }).
		Returning("id", "score").
		One(ctx)
	if err != nil || updated.ID != first.ID || updated.Score != 5 || updated.Name != "" {
		t.Fatalf("do update = %+v, %v; want id %d, score 5 and no name", updated, err, first.ID)
	}
}
