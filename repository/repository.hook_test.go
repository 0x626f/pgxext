package repository

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// scopedItem filters every statement by tenant and records the hooks called.
type scopedItem struct {
	NoIndexes
	ID     int    `db:"id"`
	Tenant string `db:"tenant"`
	Name   string `db:"name"`
}

func (scopedItem) Table() string  { return "scoped_items" }
func (scopedItem) Schema() string { return "" }

func (scopedItem) OnSelect(query *SelectQuery[scopedItem]) error {
	query.Where("tenant", Equals, "acme")
	return nil
}

func (scopedItem) OnInsert(query *InsertQuery[scopedItem]) error {
	query.Set("tenant", "acme")
	return nil
}

func (scopedItem) OnUpdate(query *UpdateQuery[scopedItem]) error {
	query.Where("tenant", Equals, "acme")
	return nil
}

func (scopedItem) OnDelete(query *DeleteQuery[scopedItem]) error {
	query.WhereGroup(func(group *Conditions) {
		group.Where("tenant", Equals, "acme").OrWhere("tenant", IsNull)
	})
	return nil
}

var errRejected = errors.New("rejected")

// rejectingItem fails every hook.
type rejectingItem struct {
	NoIndexes
	ID int `db:"id"`
}

func (rejectingItem) Table() string                              { return "rejecting_items" }
func (rejectingItem) Schema() string                             { return "" }
func (rejectingItem) OnSelect(*SelectQuery[rejectingItem]) error { return errRejected }
func (rejectingItem) OnInsert(*InsertQuery[rejectingItem]) error { return errRejected }
func (rejectingItem) OnUpdate(*UpdateQuery[rejectingItem]) error { return errRejected }
func (rejectingItem) OnDelete(*DeleteQuery[rejectingItem]) error { return errRejected }

var errRecorded = errors.New("recorded")

// recordingTx records the SQL sent to it and fails every statement, so
// execution methods can be checked without a database.
type recordingTx struct {
	pgx.Tx
	sql *[]string
}

func (tx recordingTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	*tx.sql = append(*tx.sql, sql)
	return pgconn.CommandTag{}, errRecorded
}

func (tx recordingTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	*tx.sql = append(*tx.sql, sql)
	return nil, errRecorded
}

func (tx recordingTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	*tx.sql = append(*tx.sql, sql)
	return failedRow{}
}

type failedRow struct{}

func (failedRow) Scan(...any) error { return errRecorded }

func buildSQL(t *testing.T, statement Statement) string {
	t.Helper()
	sql, _, err := statement.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return sql
}

func TestHooksChangeEveryBuiltStatement(t *testing.T) {
	repo := NewRepository[scopedItem](nil)
	for name, test := range map[string]struct {
		statement Statement
		want      string
	}{
		"select": {
			statement: repo.Select().Where("name", Equals, "a").OrWhere("name", Equals, "b"),
			want:      "SELECT id, tenant, name FROM scoped_items WHERE (name = $1 OR name = $2) AND tenant = $3",
		},
		"insert": {
			statement: repo.Insert().Set("name", "a"),
			want:      "INSERT INTO scoped_items (name, tenant) VALUES ($1, $2)",
		},
		"update": {
			statement: repo.Update().Set("name", "b").Where("id", Equals, 1).OrWhere("id", Equals, 2),
			want:      "UPDATE scoped_items SET name = $1 WHERE (id = $2 OR id = $3) AND tenant = $4",
		},
		"delete": {
			statement: repo.Delete().Where("id", Equals, 1),
			want:      "DELETE FROM scoped_items WHERE id = $1 AND ((tenant = $2 OR tenant IS NULL))",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := buildSQL(t, test.statement); got != test.want {
				t.Fatalf("SQL = %q\nwant  %q", got, test.want)
			}
		})
	}
}

func TestHooksApplyOnceAndLeaveTheCallersQueryUnchanged(t *testing.T) {
	repo := NewRepository[scopedItem](nil)
	query := repo.Select().Where("name", Equals, "a")
	first := buildSQL(t, query)
	second := buildSQL(t, query)
	if first != second {
		t.Fatalf("second Build = %q, want %q", second, first)
	}
	if len(query.wheres) != 1 {
		t.Fatalf("caller's conditions = %d, want 1", len(query.wheres))
	}

	insert := repo.Insert().Set("name", "a")
	buildSQL(t, insert)
	if len(insert.sets) != 1 {
		t.Fatalf("caller's sets = %d, want 1", len(insert.sets))
	}
}

func TestHooksApplyToEveryExecutionMethod(t *testing.T) {
	repo := NewRepository[scopedItem](nil)
	ctx := t.Context()
	var sql []string
	tx := recordingTx{sql: &sql}

	_, _ = repo.Select().Execute(ctx, tx)
	_, _ = repo.Select().First(ctx, tx)
	_, _ = repo.Select().One(ctx, tx)
	_, _ = repo.Select().Exists(ctx, tx)
	_, _ = repo.Select().Count(ctx, tx)
	_, _ = repo.Insert().Set("name", "a").Execute(ctx, tx)
	_, _ = repo.Insert().Set("name", "a").All(ctx, tx)
	_, _ = repo.Update().Set("name", "a").Execute(ctx, tx)
	_, _ = repo.Update().Set("name", "a").One(ctx, tx)
	_, _ = repo.Delete().Execute(ctx, tx)
	_, _ = repo.Delete().All(ctx, tx)
	_, _ = Collect[scopedItem](ctx, repo.Select(), tx)

	want := []string{
		"SELECT id, tenant, name FROM scoped_items WHERE tenant = $1",
		"SELECT id, tenant, name FROM scoped_items WHERE tenant = $1 LIMIT 1",
		"SELECT id, tenant, name FROM scoped_items WHERE tenant = $1 LIMIT 2",
		"SELECT EXISTS(SELECT 1 FROM scoped_items WHERE tenant = $1)",
		"SELECT COUNT(*) FROM scoped_items WHERE tenant = $1",
		"INSERT INTO scoped_items (name, tenant) VALUES ($1, $2)",
		"INSERT INTO scoped_items (name, tenant) VALUES ($1, $2) RETURNING id, tenant, name",
		"UPDATE scoped_items SET name = $1 WHERE tenant = $2",
		"UPDATE scoped_items SET name = $1 WHERE tenant = $2 RETURNING id, tenant, name",
		"DELETE FROM scoped_items WHERE ((tenant = $1 OR tenant IS NULL))",
		"DELETE FROM scoped_items WHERE ((tenant = $1 OR tenant IS NULL)) RETURNING id, tenant, name",
		"SELECT id, tenant, name FROM scoped_items WHERE tenant = $1",
	}
	if !slices.Equal(sql, want) {
		t.Fatalf("SQL =\n%q\nwant\n%q", sql, want)
	}
}

func TestHookErrorStopsTheStatement(t *testing.T) {
	repo := NewRepository[rejectingItem](nil)
	ctx := t.Context()
	var sql []string
	tx := recordingTx{sql: &sql}

	for name, run := range map[string]func() error{
		"select build": func() error { _, _, err := repo.Select().Build(); return err },
		"select execute": func() error {
			_, err := repo.Select().Execute(ctx, tx)
			return err
		},
		"exists": func() error { _, err := repo.Select().Exists(ctx, tx); return err },
		"count":  func() error { _, err := repo.Select().Count(ctx, tx); return err },
		"insert": func() error {
			_, err := repo.Insert().Set("id", 1).Execute(ctx, tx)
			return err
		},
		"update": func() error {
			_, err := repo.Update().Set("id", 1).Execute(ctx, tx)
			return err
		},
		"delete": func() error { _, err := repo.Delete().Execute(ctx, tx); return err },
	} {
		t.Run(name, func(t *testing.T) {
			if err := run(); !errors.Is(err, errRejected) {
				t.Fatalf("err = %v, want errRejected", err)
			}
		})
	}
	if len(sql) != 0 {
		t.Fatalf("SQL sent = %q, want none", sql)
	}
}

// orderedHook records its name on every hook and fails when fail is set.
type orderedHook struct {
	name  string
	calls *[]string
	fail  bool
}

func (hook orderedHook) record() error {
	*hook.calls = append(*hook.calls, hook.name)
	if hook.fail {
		return errRejected
	}
	return nil
}

func (hook orderedHook) OnSelect(*SelectQuery[scopedItem]) error { return hook.record() }
func (hook orderedHook) OnInsert(*InsertQuery[scopedItem]) error { return hook.record() }
func (hook orderedHook) OnUpdate(*UpdateQuery[scopedItem]) error { return hook.record() }
func (hook orderedHook) OnDelete(*DeleteQuery[scopedItem]) error { return hook.record() }

func TestHookHelpersRunHooksInOrderUntilTheFirstError(t *testing.T) {
	repo := NewRepository[scopedItem](nil)
	for name, run := range map[string]func(...IEntityHook[scopedItem]) error{
		"select": func(hooks ...IEntityHook[scopedItem]) error { return OnSelect(repo.Select(), hooks...) },
		"insert": func(hooks ...IEntityHook[scopedItem]) error { return OnInsert(repo.Insert(), hooks...) },
		"update": func(hooks ...IEntityHook[scopedItem]) error { return OnUpdate(repo.Update(), hooks...) },
		"delete": func(hooks ...IEntityHook[scopedItem]) error { return OnDelete(repo.Delete(), hooks...) },
	} {
		t.Run(name, func(t *testing.T) {
			var calls []string
			err := run(
				orderedHook{name: "first", calls: &calls},
				orderedHook{name: "second", calls: &calls, fail: true},
				orderedHook{name: "third", calls: &calls},
			)
			if !errors.Is(err, errRejected) {
				t.Fatalf("err = %v, want errRejected", err)
			}
			if want := []string{"first", "second"}; !slices.Equal(calls, want) {
				t.Fatalf("calls = %q, want %q", calls, want)
			}
			if err := run(); err != nil {
				t.Fatalf("no hooks: err = %v, want nil", err)
			}
		})
	}
}

func TestHooksDoNotShareTheCallersSpareCapacity(t *testing.T) {
	repo := NewRepository[scopedItem](nil)
	base := repo.Select()
	base.wheres = make([]WhereClause, 0, 8)
	base.Where("name", Equals, "a")
	first, second := *base, *base
	if _, _, err := first.Build(); err != nil {
		t.Fatalf("Build: %v", err)
	}
	second.Where("name", Equals, "b")
	got := buildSQL(t, &first)
	if want := "SELECT id, tenant, name FROM scoped_items WHERE name = $1 AND tenant = $2"; got != want {
		t.Fatalf("first SQL = %q, want %q", got, want)
	}
	if second.wheres[1].values[0] != "b" {
		t.Fatalf("second's condition = %+v, want name = b", second.wheres[1])
	}

	// The update hook of account unsets id: its removal must not reach the
	// caller's backing array.
	accounts := NewRepository[account](nil)
	update := accounts.Update()
	update.sets = make([]SetClause, 0, 8)
	update.Set("id", "x").Set("email", "a")
	if got, want := buildSQL(t, update), "UPDATE accounts SET email = $1, updated_at = now()"; got != want {
		t.Fatalf("SQL = %q, want %q", got, want)
	}
	if len(update.sets) != 2 || update.sets[0].property != "id" || update.sets[1].property != "email" {
		t.Fatalf("caller's sets = %+v, want id and email", update.sets)
	}
}

// conflictingItem skips conflicts on name on every insert.
type conflictingItem struct {
	NoIndexes
	ID   int    `db:"id"`
	Name string `db:"name"`
}

func (conflictingItem) Table() string                                { return "conflicting_items" }
func (conflictingItem) Schema() string                               { return "" }
func (conflictingItem) OnSelect(*SelectQuery[conflictingItem]) error { return nil }
func (conflictingItem) OnUpdate(*UpdateQuery[conflictingItem]) error { return nil }
func (conflictingItem) OnDelete(*DeleteQuery[conflictingItem]) error { return nil }

func (conflictingItem) OnInsert(query *InsertQuery[conflictingItem]) error {
	query.OnConflict("name").DoNothing()
	return nil
}

func TestInsertHookLeavesTheCallersConflictClauseUnchanged(t *testing.T) {
	query := NewRepository[conflictingItem](nil).Insert().Set("name", "a").OnConflict("id")
	if got, want := buildSQL(t, query), "INSERT INTO conflicting_items (name) VALUES ($1) ON CONFLICT (id, name) DO NOTHING"; got != want {
		t.Fatalf("SQL = %q, want %q", got, want)
	}
	if !slices.Equal(query.conflict.target, []Property{"id"}) || query.conflict.nothing {
		t.Fatalf("caller's conflict = %+v, want target id without DO NOTHING", query.conflict)
	}
}
