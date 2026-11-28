package functional

import (
	"strings"
	"testing"
)

func TestFunctionBuildSQL(t *testing.T) {
	sql, err := NewFunction("public.normalize_email").
		OrReplace().
		WithArguments("value text").
		Returns("text").
		Language("sql").
		WithVolatility(Immutable).
		Strict().
		Body("SELECT lower(trim(value))").
		BuildSQL()
	if err != nil {
		t.Fatalf("BuildSQL: %v", err)
	}
	for _, want := range []string{
		`CREATE OR REPLACE FUNCTION "public"."normalize_email"(value text)`,
		`RETURNS text`,
		`LANGUAGE sql`,
		`IMMUTABLE`,
		`STRICT`,
		`SELECT lower(trim(value))`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
}

func TestFunctionDropSQL(t *testing.T) {
	sql, err := NewFunction("public.normalize_email").
		WithArguments("value text").
		DropSQL(true)
	if err != nil {
		t.Fatalf("DropSQL: %v", err)
	}
	if sql != `DROP FUNCTION IF EXISTS "public"."normalize_email"(value text);` {
		t.Fatalf("unexpected SQL: %s", sql)
	}
}

func TestFunctionBuildSQL_UsesSafeDollarQuote(t *testing.T) {
	sql, err := NewFunction("public.echo").
		Returns("text").
		Body("BEGIN\nRETURN $$quoted$$;\nEND").
		BuildSQL()
	if err != nil {
		t.Fatalf("BuildSQL: %v", err)
	}
	if !strings.Contains(sql, "$pgxext0$") {
		t.Fatalf("SQL does not use alternate dollar quote:\n%s", sql)
	}
}
