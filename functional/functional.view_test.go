package functional

import (
	"strings"
	"testing"
)

func TestViewBuildSQL(t *testing.T) {
	sql, err := NewView("public.active_users").
		OrReplace().
		As("SELECT id, email FROM users WHERE active").
		WithCheckOption(LocalCheckOption).
		BuildSQL()
	if err != nil {
		t.Fatalf("BuildSQL: %v", err)
	}
	for _, want := range []string{
		`CREATE OR REPLACE VIEW "public"."active_users" AS`,
		`SELECT id, email FROM users WHERE active`,
		`WITH LOCAL CHECK OPTION;`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
}

func TestViewDropSQL(t *testing.T) {
	sql, err := NewView("public.active_users").DropSQL(true)
	if err != nil {
		t.Fatalf("DropSQL: %v", err)
	}
	if sql != `DROP VIEW IF EXISTS "public"."active_users";` {
		t.Fatalf("unexpected SQL: %s", sql)
	}
}
