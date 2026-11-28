package migration

import (
	"strings"

	"github.com/jackc/pgx/v5"
)

// namer writes identifiers the way quote_ident does on the connected server:
// a lowercase identifier that is not a keyword stays bare, every other name
// is double-quoted. Names read from the catalog may be mixed-case or keywords,
// so every name a statement writes goes through it; PostgreSQL renders
// constraint definitions the same way, so they compare equal.
type namer struct {
	keywords map[string]struct{}
}

// quote returns name as an identifier.
func (names namer) quote(name string) string {
	if identifierPattern.MatchString(name) {
		if _, keyword := names.keywords[name]; !keyword {
			return name
		}
	}
	return pgx.Identifier{name}.Sanitize()
}

// qualified returns schema.name, or name without a schema, each quoted.
func (names namer) qualified(schema, name string) string {
	if schema == "" {
		return names.quote(name)
	}
	return names.quote(schema) + "." + names.quote(name)
}

// path quotes each part of a dotted name such as schema.table.
func (names namer) path(dotted string) string {
	parts := strings.Split(dotted, ".")
	for index, part := range parts {
		parts[index] = names.quote(part)
	}
	return strings.Join(parts, ".")
}

// list quotes and joins column names.
func (names namer) list(columns []string) string {
	quoted := make([]string, len(columns))
	for index, column := range columns {
		quoted[index] = names.quote(column)
	}
	return strings.Join(quoted, ", ")
}
