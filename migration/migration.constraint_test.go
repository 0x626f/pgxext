package migration

import (
	"errors"
	"github.com/0x626f/pgxext/repository"
	"slices"
	"testing"
)

type constrainedEntity struct {
	repository.NoIndexes
	Owner   string  `db:"owner"`
	Key     string  `db:"key"`
	TaskID  string  `db:"task_id"`
	Low     int64   `db:"low"`
	High    int64   `db:"high"`
	Comment *string `db:"comment"`
}

func (constrainedEntity) Table() string  { return "jobs" }
func (constrainedEntity) Schema() string { return "app" }

func (constrainedEntity) Constraints() []Constraint {
	return []Constraint{
		Unique("owner", "key"),
		ForeignKey([]string{"owner", "task_id"}, "tasks", []string{"owner", "id"}).OnDelete("cascade"),
		ForeignKey([]string{"task_id"}, "other.tasks", []string{"id"}).OnUpdate("set  null"),
		Check("low <= high"),
		Check("(comment IS NULL) = (low = 0)"),
	}
}

func TestNewTableModelMapsTableConstraints(t *testing.T) {
	model, err := newTableModel(constrainedEntity{})
	if err != nil {
		t.Fatalf("newTableModel: %v", err)
	}
	type summary struct{ name, kind, definition string }
	var got []summary
	for _, constraint := range model.constraints(namer{}) {
		got = append(got, summary{constraint.name, constraint.kind, constraint.definition})
	}
	want := []summary{
		{"jobs_owner_key_key", "u", "UNIQUE (owner, key)"},
		{"jobs_owner_task_id_fkey", "f", "FOREIGN KEY (owner, task_id) REFERENCES app.tasks(owner, id) ON DELETE CASCADE"},
		{"jobs_task_id_fkey", "f", "FOREIGN KEY (task_id) REFERENCES other.tasks(id) ON UPDATE SET NULL"},
		{"jobs_check", "c", "CHECK (low <= high)"},
		{"jobs_check1", "c", "CHECK ((comment IS NULL) = (low = 0))"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("constraints =\n%+v\nwant\n%+v", got, want)
	}
}

type invalidConstraintEntity struct {
	repository.NoIndexes
	Owner string `db:"owner" migrate:"unique"`
	Key   string `db:"key"`
	// constraints is the entity's declaration, chosen per test case.
	constraints []Constraint
}

func (invalidConstraintEntity) Table() string  { return "invalid" }
func (invalidConstraintEntity) Schema() string { return "" }

func (entity invalidConstraintEntity) Constraints() []Constraint { return entity.constraints }

func TestNewTableModelRejectsInvalidTableConstraints(t *testing.T) {
	cases := map[string][]Constraint{
		"no columns":          {Unique()},
		"unknown column":      {Unique("owner", "missing")},
		"repeated column":     {Unique("owner", "owner")},
		"same name as a tag":  {Unique("owner")},
		"same unique twice":   {Unique("owner", "key"), Unique("owner", "key")},
		"column count":        {ForeignKey([]string{"owner", "key"}, "owners", []string{"id"})},
		"referenced table":    {ForeignKey([]string{"owner"}, "Owners", []string{"id"})},
		"referenced column":   {ForeignKey([]string{"owner"}, "owners", []string{"ID"})},
		"referential action":  {ForeignKey([]string{"owner"}, "owners", []string{"id"}).OnDelete("explode")},
		"action on a unique":  {Unique("owner", "key").OnDelete("cascade")},
		"empty check":         {Check(" ")},
		"zero constraint":     {{}},
		"action on a check":   {Check("key <> ''").OnUpdate("cascade")},
		"unknown fk column":   {ForeignKey([]string{"missing"}, "owners", []string{"id"})},
		"duplicate fk column": {ForeignKey([]string{"key", "key"}, "owners", []string{"id", "code"})},
	}
	for name, constraints := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := newTableModel(invalidConstraintEntity{constraints: constraints}); !errors.Is(err, ErrInvalidEntity) {
				t.Fatalf("err = %v, want ErrInvalidEntity", err)
			}
		})
	}
}
