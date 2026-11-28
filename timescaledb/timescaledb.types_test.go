package timescaledb

import "testing"

func TestRelationQuotesHostileLookingIdentifiers(t *testing.T) {
	relation := Relation{Schema: "metrics.schema", Name: `observations"; DROP TABLE x;--`}
	got, err := relation.quoted()
	if err != nil {
		t.Fatalf("quoted: %v", err)
	}
	want := `"metrics.schema"."observations""; DROP TABLE x;--"`
	if got != want {
		t.Fatalf("quoted = %s, want %s", got, want)
	}
}

func TestIdentifiersRejectEmptyAndNUL(t *testing.T) {
	for _, test := range []struct {
		name string
		fn   func() error
	}{
		{"empty relation", func() error { return (Relation{}).validate() }},
		{"relation NUL", func() error { return (Relation{Name: "bad\x00name"}).validate() }},
		{"empty column", func() error { return Column("").validate() }},
		{"alias NUL", func() error { return Alias("bad\x00alias").validate() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.fn(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestSQLLiteralEscapesQuotesAndBackslashes(t *testing.T) {
	got := sqlLiteral(`name\'; DROP TABLE observations;--`)
	want := `E'name\\''; DROP TABLE observations;--'`
	if got != want {
		t.Fatalf("sqlLiteral = %q, want %q", got, want)
	}
}
