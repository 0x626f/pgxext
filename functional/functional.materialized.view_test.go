package functional

import (
	"strings"
	"testing"
)

func TestMaterializedViewBuildSQL(t *testing.T) {
	sql, err := NewMaterializedView("public.user_totals").
		IfNotExists().
		WithStorageParameter("fillfactor", "80").
		InTablespace("fast_space").
		As("SELECT user_id, count(*) AS total FROM orders GROUP BY user_id").
		WithNoData().
		BuildSQL()
	if err != nil {
		t.Fatalf("BuildSQL: %v", err)
	}
	for _, want := range []string{
		`CREATE MATERIALIZED VIEW IF NOT EXISTS "public"."user_totals"`,
		`WITH (fillfactor = 80)`,
		`TABLESPACE "fast_space"`,
		`SELECT user_id, count(*) AS total FROM orders GROUP BY user_id`,
		`WITH NO DATA;`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
}

func TestMaterializedViewRefreshSQL(t *testing.T) {
	sql, err := NewMaterializedView("public.user_totals").RefreshSQL(true, true)
	if err != nil {
		t.Fatalf("RefreshSQL: %v", err)
	}
	if sql != `REFRESH MATERIALIZED VIEW CONCURRENTLY "public"."user_totals" WITH DATA;` {
		t.Fatalf("unexpected SQL: %s", sql)
	}
}
