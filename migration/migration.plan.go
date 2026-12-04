package migration

import (
	"os"
	"slices"
	"strings"
)

// Plan is the SQL a synchronization runs, in order. Migrator.PlanUp and
// Migrator.PlanDown return it without changing the database; Up and Down
// return the error of running it.
type Plan struct {
	statements []string
}

// Statements returns the planned statements.
func (plan *Plan) Statements() []string {
	return slices.Clone(plan.statements)
}

// Empty reports whether the database already matches the entities.
func (plan *Plan) Empty() bool {
	return len(plan.statements) == 0
}

// String renders the plan as a SQL script, one statement per line.
func (plan *Plan) String() string {
	var builder strings.Builder
	for _, statement := range plan.statements {
		builder.WriteString(statement)
		builder.WriteString(";\n")
	}
	return builder.String()
}

// WriteFile writes the plan's SQL script to path, replacing the file.
func (plan *Plan) WriteFile(path string) error {
	// #nosec G306 -- a migration script holds DDL, not secrets, and is meant to be shared.
	return os.WriteFile(path, []byte(plan.String()), 0o644)
}

func (plan *Plan) add(statement string) {
	plan.statements = append(plan.statements, statement)
}
