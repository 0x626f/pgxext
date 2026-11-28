package repository

import (
	"fmt"
	"strings"
)

// Conditions collects the conditions of a parenthesized group, built by the
// function passed to WhereGroup or OrWhereGroup:
//
//	query.WhereGroup(func(group *Conditions) {
//		group.Where("state", Equals, "ready").OrWhere("state", Equals, "claimed")
//	})
type Conditions struct {
	clauses []WhereClause
}

// Where adds an AND condition. A value may be an Expression.
func (conditions *Conditions) Where(prop Property, op Operator, values ...any) *Conditions {
	conditions.clauses = append(conditions.clauses, WhereClause{property: prop, op: op, values: values})
	return conditions
}

// OrWhere adds an OR condition. A value may be an Expression.
func (conditions *Conditions) OrWhere(prop Property, op Operator, values ...any) *Conditions {
	conditions.clauses = append(conditions.clauses, WhereClause{property: prop, op: op, values: values, or: true})
	return conditions
}

// WhereExpression adds expression as an AND condition.
func (conditions *Conditions) WhereExpression(expression Expression) *Conditions {
	conditions.clauses = append(conditions.clauses, expressionClause(expression, false))
	return conditions
}

// OrWhereExpression adds expression as an OR condition.
func (conditions *Conditions) OrWhereExpression(expression Expression) *Conditions {
	conditions.clauses = append(conditions.clauses, expressionClause(expression, true))
	return conditions
}

// WhereGroup adds a nested group as an AND condition.
func (conditions *Conditions) WhereGroup(build func(*Conditions)) *Conditions {
	conditions.clauses = append(conditions.clauses, groupClause(build, false))
	return conditions
}

// OrWhereGroup adds a nested group as an OR condition.
func (conditions *Conditions) OrWhereGroup(build func(*Conditions)) *Conditions {
	conditions.clauses = append(conditions.clauses, groupClause(build, true))
	return conditions
}

func expressionClause(expression Expression, or bool) WhereClause {
	return WhereClause{expression: &expression, or: or}
}

func groupClause(build func(*Conditions), or bool) WhereClause {
	var group Conditions
	if build != nil {
		build(&group)
	}
	return WhereClause{group: group.clauses, grouped: true, or: or}
}

// buildWhereSQL builds WHERE SQL.
func buildWhereSQL(wheres []WhereClause, args *[]any) (string, error) {
	if len(wheres) == 0 {
		return "", nil
	}
	conditions, err := buildConditionsSQL(wheres, args)
	if err != nil {
		return "", err
	}
	return "WHERE " + conditions, nil
}

// buildConditionsSQL joins clauses into one condition: consecutive OR clauses
// form a parenthesized group, and groups are joined by AND.
func buildConditionsSQL(wheres []WhereClause, args *[]any) (string, error) {
	type group []WhereClause
	var groups []group
	for _, w := range wheres {
		if !w.or || len(groups) == 0 {
			groups = append(groups, group{w})
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], w)
		}
	}

	andParts := make([]string, len(groups))
	for i, g := range groups {
		if len(g) == 1 {
			sql, err := whereClauseSQL(g[0], args)
			if err != nil {
				return "", err
			}
			andParts[i] = sql
		} else {
			orParts := make([]string, len(g))
			for j, w := range g {
				sql, err := whereClauseSQL(w, args)
				if err != nil {
					return "", err
				}
				orParts[j] = sql
			}
			andParts[i] = "(" + strings.Join(orParts, " OR ") + ")"
		}
	}
	return strings.Join(andParts, " AND "), nil
}

// whereClauseSQL builds one WHERE clause.
func whereClauseSQL(w WhereClause, args *[]any) (string, error) {
	switch {
	case w.grouped:
		if len(w.group) == 0 {
			return "", fmt.Errorf("repository: empty WHERE group")
		}
		sql, err := buildConditionsSQL(w.group, args)
		if err != nil {
			return "", err
		}
		return "(" + sql + ")", nil
	case w.expression != nil:
		sql, err := w.expression.render(args)
		if err != nil {
			return "", err
		}
		return "(" + sql + ")", nil
	}

	switch w.op {
	case IsNull, IsNotNull:
		return w.property + " " + w.op.String(), nil

	case In, NotIn:
		if len(w.values) == 0 {
			if w.op == In {
				return "FALSE", nil
			}
			return "TRUE", nil
		}
		ph := make([]string, len(w.values))
		for i, v := range w.values {
			placeholder, err := bind(v, args)
			if err != nil {
				return "", err
			}
			ph[i] = placeholder
		}
		return fmt.Sprintf("%s %s (%s)", w.property, w.op, strings.Join(ph, ", ")), nil

	default:
		if len(w.values) == 0 {
			return "", fmt.Errorf("repository: missing value for WHERE %q %s", w.property, w.op)
		}
		placeholder, err := bind(w.values[0], args)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s %s %s", w.property, w.op, placeholder), nil
	}
}

// whereProperties returns every property the clauses reference, including
// nested groups and the properties expressions declare.
func whereProperties(wheres []WhereClause) []Property {
	props := make([]Property, 0, len(wheres))
	for _, w := range wheres {
		switch {
		case w.grouped:
			props = append(props, whereProperties(w.group)...)
		case w.expression != nil:
			props = append(props, w.expression.properties...)
		default:
			props = append(props, w.property)
			props = append(props, expressionProperties(w.values...)...)
		}
	}
	return props
}
