package migration

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// IEntityConstraints is implemented by an entity that declares table
// constraints the migrate tag cannot express: a UNIQUE or FOREIGN KEY over
// several columns, or a CHECK over several columns. Like Table and Schema,
// Constraints is implemented on the value receiver. Up adds the constraints
// with the column constraints and, as for those, drops any constraint the
// entity no longer declares.
type IEntityConstraints interface {
	Constraints() []Constraint
}

// Constraint is a table constraint declared by IEntityConstraints. It is
// named as PostgreSQL names an unnamed constraint: <table>_<columns>_key for
// a UNIQUE, <table>_<columns>_fkey for a FOREIGN KEY and <table>_check for a
// CHECK, followed by 1, 2, … for every further CHECK of the table.
type Constraint struct {
	kind       string
	columns    []string
	check      string
	references *reference
	err        error
}

// Unique declares a UNIQUE constraint over columns, in the given order.
func Unique(columns ...string) Constraint {
	return Constraint{kind: "u", columns: columns}
}

// ForeignKey declares a FOREIGN KEY from columns to the referenced columns
// of table, position by position. An unqualified table is in the entity's
// schema, as with the references tag option.
func ForeignKey(columns []string, table string, referenced []string) Constraint {
	return Constraint{kind: "f", columns: columns, references: &reference{table: table, columns: referenced}}
}

// Check declares a CHECK constraint whose expression may use several
// columns. The expression is trusted SQL, as with the check tag option.
func Check(expression string) Constraint {
	return Constraint{kind: "c", check: expression}
}

// OnDelete sets the ON DELETE action of a foreign key: CASCADE, RESTRICT,
// SET NULL, SET DEFAULT or NO ACTION.
func (constraint Constraint) OnDelete(action string) Constraint {
	return constraint.withAction("on_delete", action)
}

// OnUpdate sets the ON UPDATE action of a foreign key: CASCADE, RESTRICT,
// SET NULL, SET DEFAULT or NO ACTION.
func (constraint Constraint) OnUpdate(action string) Constraint {
	return constraint.withAction("on_update", action)
}

// withAction returns a copy of constraint with a referential action. An
// invalid action is kept as an error that the table model reports.
func (constraint Constraint) withAction(key, action string) Constraint {
	if constraint.err != nil {
		return constraint
	}
	if constraint.references == nil {
		constraint.err = fmt.Errorf("%s needs a foreign key", key)
		return constraint
	}
	normalized := strings.ToUpper(strings.Join(strings.Fields(action), " "))
	if !slices.Contains(referentialAction, normalized) {
		constraint.err = fmt.Errorf("%s %q is not a referential action", key, action)
		return constraint
	}
	target := *constraint.references
	if key == "on_delete" {
		target.onDelete = normalized
	} else {
		target.onUpdate = normalized
	}
	constraint.references = &target
	return constraint
}

// tableConstraints maps the constraints an entity declares through
// IEntityConstraints, validated against the model's columns.
func (model tableModel) tableConstraints(declared []Constraint) ([]constraintModel, error) {
	var constraints []constraintModel
	checks := 0
	for _, constraint := range declared {
		if constraint.err != nil {
			return nil, constraint.err
		}
		switch constraint.kind {
		case "u", "f":
			if err := model.requireColumns(constraint.columns); err != nil {
				return nil, err
			}
		case "c":
			if strings.TrimSpace(constraint.check) == "" {
				return nil, fmt.Errorf("check constraint has no expression")
			}
		default:
			return nil, fmt.Errorf("constraint is not built by Unique, ForeignKey or Check")
		}
		switch constraint.kind {
		case "u":
			constraints = append(constraints, constraintModel{
				name:    constraintName(model.table, strings.Join(constraint.columns, "_"), "key"),
				kind:    "u",
				columns: slices.Clone(constraint.columns),
			})
		case "f":
			target := *constraint.references
			if err := target.validate(len(constraint.columns)); err != nil {
				return nil, err
			}
			// An unqualified referenced table is in the entity's schema.
			if model.schema != "" && !strings.Contains(target.table, ".") {
				target.table = model.schema + "." + target.table
			}
			target.columns = slices.Clone(target.columns)
			constraints = append(constraints, constraintModel{
				name:       constraintName(model.table, strings.Join(constraint.columns, "_"), "fkey"),
				kind:       "f",
				columns:    slices.Clone(constraint.columns),
				references: &target,
			})
		case "c":
			suffix := "check"
			if checks > 0 {
				suffix += strconv.Itoa(checks)
			}
			checks++
			constraints = append(constraints, constraintModel{
				name:  constraintName(model.table, "", suffix),
				kind:  "c",
				check: constraint.check,
			})
		}
	}
	return constraints, nil
}

// requireColumns checks that columns is a non-empty list of distinct columns
// of the model.
func (model tableModel) requireColumns(columns []string) error {
	if len(columns) == 0 {
		return fmt.Errorf("constraint has no columns")
	}
	for index, name := range columns {
		if slices.Contains(columns[:index], name) {
			return fmt.Errorf("constraint lists column %q twice", name)
		}
		if !slices.ContainsFunc(model.columns, func(column columnModel) bool { return column.name == name }) {
			return fmt.Errorf("constraint column %q is not a column of the entity", name)
		}
	}
	return nil
}

// validate checks a foreign key target that references count columns.
func (target reference) validate(count int) error {
	if !referenceTablePattern.MatchString(target.table) {
		return fmt.Errorf("foreign key table %q is not a lowercase identifier or schema.table", target.table)
	}
	if len(target.columns) != count {
		return fmt.Errorf("foreign key over %d columns references %d", count, len(target.columns))
	}
	for _, column := range target.columns {
		if !identifierPattern.MatchString(column) {
			return fmt.Errorf("foreign key column %q is not a lowercase identifier", column)
		}
	}
	return nil
}
