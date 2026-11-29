package repository

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ConflictUpdate builds the DO UPDATE action of an INSERT … ON CONFLICT,
// configured by the function passed to InsertQuery.DoUpdate:
//
//	insert.OnConflict("network", "chain").DoUpdate(func(update *ConflictUpdate) {
//		update.SetExcluded("wallet_id").Set("updated_at", Raw("NOW()"))
//	})
type ConflictUpdate struct {
	sets       []SetClause
	conditions Conditions
}

// Set assigns value, which may be an Expression such as Excluded, to prop.
func (update *ConflictUpdate) Set(prop Property, value any) *ConflictUpdate {
	update.sets = append(update.sets, SetClause{property: prop, value: value})
	return update
}

// SetExcluded assigns each prop its value from the row proposed for
// insertion: prop = EXCLUDED.prop.
func (update *ConflictUpdate) SetExcluded(props ...Property) *ConflictUpdate {
	for _, prop := range props {
		update.Set(prop, Excluded(prop))
	}
	return update
}

// Where adds an AND condition that the existing row must meet to be updated.
func (update *ConflictUpdate) Where(prop Property, op Operator, values ...any) *ConflictUpdate {
	update.conditions.Where(prop, op, values...)
	return update
}

// OrWhere adds an OR condition that the existing row must meet to be updated.
func (update *ConflictUpdate) OrWhere(prop Property, op Operator, values ...any) *ConflictUpdate {
	update.conditions.OrWhere(prop, op, values...)
	return update
}

// WhereExpression adds expression as an AND condition.
func (update *ConflictUpdate) WhereExpression(expression Expression) *ConflictUpdate {
	update.conditions.WhereExpression(expression)
	return update
}

// WhereGroup adds a parenthesized group as an AND condition.
func (update *ConflictUpdate) WhereGroup(build func(*Conditions)) *ConflictUpdate {
	update.conditions.WhereGroup(build)
	return update
}

// conflictClause is an ON CONFLICT clause: a target (columns, a constraint or
// none) and the DO NOTHING or DO UPDATE action.
type conflictClause struct {
	target     []Property
	predicate  *Expression
	constraint string
	nothing    bool
	update     *ConflictUpdate
}

// properties returns the properties the clause references.
func (conflict *conflictClause) properties() []Property {
	properties := slices.Clone(conflict.target)
	if conflict.predicate != nil {
		properties = append(properties, conflict.predicate.properties...)
	}
	if conflict.update != nil {
		for _, set := range conflict.update.sets {
			properties = append(properties, set.property)
			properties = append(properties, expressionProperties(set.value)...)
		}
		properties = append(properties, whereProperties(conflict.update.conditions.clauses)...)
	}
	return properties
}

// write renders the clause after the VALUES list.
func (conflict *conflictClause) write(sb *strings.Builder, args *[]any) error {
	switch {
	case conflict.nothing == (conflict.update != nil):
		return errors.New("repository: ON CONFLICT needs exactly one of DoNothing or DoUpdate")
	case conflict.update != nil && len(conflict.target) == 0 && conflict.constraint == "":
		return errors.New("repository: ON CONFLICT DO UPDATE needs OnConflict columns or OnConstraint")
	case conflict.constraint != "" && !isIdentifier(conflict.constraint):
		return fmt.Errorf("repository: invalid conflict constraint %q", conflict.constraint)
	}

	sb.WriteString(" ON CONFLICT")
	switch {
	case conflict.constraint != "":
		sb.WriteString(" ON CONSTRAINT " + conflict.constraint)
	case len(conflict.target) > 0:
		sb.WriteString(" (" + strings.Join(conflict.target, ", ") + ")")
	}
	if conflict.predicate != nil {
		if len(conflict.target) == 0 || conflict.constraint != "" {
			return errors.New("repository: conflict predicate needs columns")
		}
		predicate, err := conflict.predicate.render(args)
		if err != nil {
			return err
		}
		sb.WriteString(" WHERE " + predicate)
	}
	if conflict.nothing {
		sb.WriteString(" DO NOTHING")
		return nil
	}

	if len(conflict.update.sets) == 0 {
		return errors.New("repository: ON CONFLICT DO UPDATE has no assignments")
	}
	assignments := make([]string, len(conflict.update.sets))
	for index, set := range conflict.update.sets {
		placeholder, err := bind(set.value, args)
		if err != nil {
			return err
		}
		assignments[index] = set.property + " = " + placeholder
	}
	sb.WriteString(" DO UPDATE SET " + strings.Join(assignments, ", "))
	clause, err := buildWhereSQL(conflict.update.conditions.clauses, args)
	if err != nil {
		return err
	}
	if clause != "" {
		sb.WriteString(" " + clause)
	}
	return nil
}
