package repository

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Expression is a SQL fragment with its own arguments, accepted wherever a
// value is accepted (Where, Set, CTEs) and by the *Expression builder methods.
//
// Each "?" in the fragment is a placeholder that the builder renumbers to $n
// when the statement is built, so expressions compose with the other clauses
// of a statement. "??" writes a literal "?" (the jsonb operators). A "?"
// inside a single-quoted literal or a double-quoted identifier is written as
// is; comments, dollar-quoted strings and E” escapes are not parsed, so a
// fragment must not contain a "?" there. The fragment is trusted SQL: only the
// properties an expression declares (Excluded) are validated.
type Expression struct {
	sql        string
	args       []any
	properties []Property
	err        error
}

// Raw returns the SQL fragment sql with one argument per "?" placeholder.
func Raw(sql string, args ...any) Expression {
	return Expression{sql: sql, args: slices.Clone(args)}
}

// Excluded references property of the row proposed for insertion, for
// INSERT … ON CONFLICT DO UPDATE: EXCLUDED.property.
func Excluded(property Property) Expression {
	if !isIdentifier(property) {
		return Expression{err: fmt.Errorf("%w: invalid excluded property %q", ErrInvalidExpression, property)}
	}
	return Expression{sql: "EXCLUDED." + property, properties: []Property{property}}
}

// Cast binds value as a placeholder cast to sqlType: $n::sqlType.
func Cast(value any, sqlType string) Expression {
	if !isSQLType(sqlType) {
		return Expression{err: fmt.Errorf("%w: invalid SQL type %q", ErrInvalidExpression, sqlType)}
	}
	return Expression{sql: "?::" + sqlType, args: []any{value}}
}

// Any binds values as one array placeholder, for comparisons against every
// element: Where("id", Equals, Any(ids, "uuid[]")) is id = ANY($n::uuid[]).
// Unlike In it sends a single argument whatever the number of values.
func Any(values any, sqlType string) Expression {
	if !isSQLType(sqlType) {
		return Expression{err: fmt.Errorf("%w: invalid SQL type %q", ErrInvalidExpression, sqlType)}
	}
	return Expression{sql: "ANY(?::" + sqlType + ")", args: []any{values}}
}

// render appends the expression's arguments to args and returns its SQL with
// the placeholders renumbered after the arguments already in args.
func (expression Expression) render(args *[]any) (string, error) {
	if expression.err != nil {
		return "", expression.err
	}
	var builder strings.Builder
	used := 0
	sql := expression.sql
	for index := 0; index < len(sql); index++ {
		current := sql[index]
		switch {
		case current == '\'' || current == '"':
			end := quotedEnd(sql, index)
			builder.WriteString(sql[index:end])
			index = end - 1
		case current == '?' && index+1 < len(sql) && sql[index+1] == '?':
			builder.WriteByte('?')
			index++
		case current == '?':
			if used == len(expression.args) {
				return "", fmt.Errorf("%w: %q has more placeholders than its %d arguments", ErrInvalidExpression, sql, len(expression.args))
			}
			*args = append(*args, expression.args[used])
			used++
			builder.WriteString("$" + strconv.Itoa(len(*args)))
		default:
			builder.WriteByte(current)
		}
	}
	if used != len(expression.args) {
		return "", fmt.Errorf("%w: %q has %d placeholders for %d arguments", ErrInvalidExpression, sql, used, len(expression.args))
	}
	return builder.String(), nil
}

// quotedEnd returns the index after the quoted section that starts at start.
// A doubled quote inside the section is an escaped quote.
func quotedEnd(sql string, start int) int {
	quote := sql[start]
	for index := start + 1; index < len(sql); index++ {
		if sql[index] != quote {
			continue
		}
		if index+1 < len(sql) && sql[index+1] == quote {
			index++
			continue
		}
		return index + 1
	}
	return len(sql)
}

// bind appends value to args and returns its placeholder, or renders value
// when it is an Expression.
func bind(value any, args *[]any) (string, error) {
	if expression, ok := value.(Expression); ok {
		return expression.render(args)
	}
	*args = append(*args, value)
	return "$" + strconv.Itoa(len(*args)), nil
}

// expressionProperties returns the properties declared by the Expression
// values among values.
func expressionProperties(values ...any) []Property {
	var properties []Property
	for _, value := range values {
		if expression, ok := value.(Expression); ok {
			properties = append(properties, expression.properties...)
		}
	}
	return properties
}

// sqlTypePattern is the grammar of a type name: an optionally schema
// qualified name, then only the words SQL type names use (precision,
// varying, with or without time zone, interval fields), a digits-only (n) or
// (n, m) modifier and array dimensions: uuid, double precision,
// character varying(10)[], numeric(78, 0), timestamp(3) with time zone,
// interval day to second(3), schema.type. No other SQL can follow.
var sqlTypePattern = regexp.MustCompile(`(?i)^(?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*(?: (?:precision|varying))?(?:\(\d+(?: ?, ?\d+)?\))?(?: (?:with|without) time zone)?(?: (?:year|month|day|hour|minute|second)(?: to (?:month|hour|minute|second))?(?:\(\d+\))?)?(?:\[\d*\])*$`)

// isSQLType reports whether sqlType is a type name by sqlTypePattern.
func isSQLType(sqlType string) bool {
	return sqlTypePattern.MatchString(sqlType)
}
