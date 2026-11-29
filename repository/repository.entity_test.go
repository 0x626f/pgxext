package repository

import (
	"encoding/json"
	"slices"
	"testing"
)

// account combines several entity properties, so it implements IEntityHook
// with the helpers.
type account struct {
	NoIndexes
	PrimaryKeyUUIDEntityProperty[account]
	CreatedAtEntityProperty[account]
	UpdatedAtEntityProperty[account]
	Email string `db:"email"`
}

func (account) Table() string  { return "accounts" }
func (account) Schema() string { return "" }

func (entity account) OnSelect(query *SelectQuery[account]) error {
	return OnSelect(query, entity.PrimaryKeyUUIDEntityProperty, entity.CreatedAtEntityProperty, entity.UpdatedAtEntityProperty)
}

func (entity account) OnInsert(query *InsertQuery[account]) error {
	return OnInsert(query, entity.PrimaryKeyUUIDEntityProperty, entity.CreatedAtEntityProperty, entity.UpdatedAtEntityProperty)
}

func (entity account) OnUpdate(query *UpdateQuery[account]) error {
	return OnUpdate(query, entity.PrimaryKeyUUIDEntityProperty, entity.CreatedAtEntityProperty, entity.UpdatedAtEntityProperty)
}

func (entity account) OnDelete(query *DeleteQuery[account]) error {
	return OnDelete(query, entity.PrimaryKeyUUIDEntityProperty, entity.CreatedAtEntityProperty, entity.UpdatedAtEntityProperty)
}

// counter embeds one entity property and inherits its hooks.
type counter struct {
	NoIndexes
	PrimaryKeySequenceEntityProperty[counter]
	Value int64 `db:"value"`
}

func (counter) Table() string  { return "counters" }
func (counter) Schema() string { return "" }

// pointerHooked implements its hooks on the pointer receiver, for use as
// the pointer entity type *pointerHooked.
type pointerHooked struct {
	NoIndexes
	Tenant string `db:"tenant"`
}

func (*pointerHooked) Table() string  { return "pointer_hooked" }
func (*pointerHooked) Schema() string { return "" }

func (*pointerHooked) OnSelect(query *SelectQuery[*pointerHooked]) error {
	query.Where("tenant", Equals, "acme")
	return nil
}

func (*pointerHooked) OnInsert(*InsertQuery[*pointerHooked]) error { return nil }
func (*pointerHooked) OnUpdate(*UpdateQuery[*pointerHooked]) error { return nil }
func (*pointerHooked) OnDelete(*DeleteQuery[*pointerHooked]) error { return nil }

func TestRepositoryRunsTheHooksOfAPointerEntityType(t *testing.T) {
	sql, _, err := NewRepository[*pointerHooked](nil).Select().Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if want := "SELECT tenant FROM pointer_hooked WHERE tenant = $1"; sql != want {
		t.Fatalf("SQL = %q, want %q", sql, want)
	}
}

func TestEntityPropertiesMapTheirColumns(t *testing.T) {
	if got, want := NewRepository[account](nil).properties, []Property{"id", "created_at", "updated_at", "email"}; !slices.Equal(got, want) {
		t.Fatalf("account properties = %q, want %q", got, want)
	}
	if got, want := NewRepository[counter](nil).properties, []Property{"id", "value"}; !slices.Equal(got, want) {
		t.Fatalf("counter properties = %q, want %q", got, want)
	}
}

func TestEntityPropertiesGuardTheirColumnsOnUpdate(t *testing.T) {
	accounts := NewRepository[account](nil)
	counters := NewRepository[counter](nil)
	for name, test := range map[string]struct {
		statement Statement
		want      string
		args      int
	}{
		"insert is unchanged": {
			statement: accounts.Insert().Entity(&account{Email: "a"}).Omit("id", "created_at", "updated_at"),
			want:      "INSERT INTO accounts (email) VALUES ($1)",
			args:      1,
		},
		"insert keeps set columns": {
			statement: accounts.Insert().Set("id", "x").Set("created_at", Raw("now()")).Set("email", "a"),
			want:      "INSERT INTO accounts (id, created_at, email) VALUES ($1, now(), $2)",
			args:      2,
		},
		"update stamps updated_at": {
			statement: accounts.Update().Set("email", "b").Where("email", Equals, "a"),
			want:      "UPDATE accounts SET email = $1, updated_at = now() WHERE email = $2",
			args:      2,
		},
		"update drops id and created_at and replaces updated_at": {
			statement: accounts.Update().Set("id", "x").Set("created_at", "t").Set("updated_at", "t").Set("email", "b"),
			want:      "UPDATE accounts SET email = $1, updated_at = now()",
			args:      1,
		},
		"select is unchanged": {
			statement: accounts.Select().Where("email", Equals, "a"),
			want:      "SELECT id, created_at, updated_at, email FROM accounts WHERE email = $1",
			args:      1,
		},
		"delete is unchanged": {
			statement: accounts.Delete().Where("email", Equals, "a"),
			want:      "DELETE FROM accounts WHERE email = $1",
			args:      1,
		},
		"sequence insert is unchanged": {
			statement: counters.Insert().Entity(&counter{Value: 1}).Omit("id").Returning("id"),
			want:      "INSERT INTO counters (value) VALUES ($1) RETURNING id",
			args:      1,
		},
		"sequence update drops a set id": {
			statement: counters.Update().Set("id", 9).Set("value", 2).Where("id", Equals, 1),
			want:      "UPDATE counters SET value = $1 WHERE id = $2",
			args:      2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			sql, args, err := test.statement.Build()
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if sql != test.want {
				t.Fatalf("SQL = %q\nwant  %q", sql, test.want)
			}
			if len(args) != test.args {
				t.Fatalf("args = %v, want %d", args, test.args)
			}
		})
	}
}

func TestEntityPropertiesDoNotTurnEmptyStatementsIntoWrites(t *testing.T) {
	accounts := NewRepository[account](nil)
	for name, statement := range map[string]Statement{
		"insert": accounts.Insert(),
		"update": accounts.Update().Where("email", Equals, "a"),
	} {
		t.Run(name, func(t *testing.T) {
			if sql, _, err := statement.Build(); err == nil {
				t.Fatalf("Build = %q, want an error for an empty statement", sql)
			}
		})
	}
}

func TestEntityPropertiesMarshalLowerCamelJSON(t *testing.T) {
	type record struct {
		PrimaryKeySequenceEntityProperty[account]
		CreatedAtEntityProperty[account]
		UpdatedAtEntityProperty[account]
	}
	raw, err := json.Marshal(record{})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err = json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "createdAt", "updatedAt"} {
		if _, ok := keys[key]; !ok || len(keys) != 3 {
			t.Fatalf("marshalled keys = %v, want id, createdAt and updatedAt", keys)
		}
	}
	uuid, err := json.Marshal(PrimaryKeyUUIDEntityProperty[account]{})
	if err != nil || string(uuid) != `{"id":null}` {
		t.Fatalf("uuid property = %s, %v", uuid, err)
	}
}
