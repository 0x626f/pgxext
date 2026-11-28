package migration

import (
	"slices"
	"testing"
)

func TestParseTypeNameSplitsModifiersAndDimensions(t *testing.T) {
	name := parseTypeName("timestamp(3) with time zone[][]")
	if name.base != "timestamp with time zone" || !slices.Equal(name.modifiers, []int{3}) || name.dimensions != 2 {
		t.Fatalf("parseTypeName = %+v", name)
	}
	if name := parseTypeName("numeric(20,2)"); name.base != "numeric" || !slices.Equal(name.modifiers, []int{20, 2}) {
		t.Fatalf("parseTypeName = %+v", name)
	}
}

func TestLossyConversionClassifiesTypeChanges(t *testing.T) {
	for _, test := range []struct {
		from, to string
		lossy    bool
	}{
		{"character varying(10)", "character varying(20)", false},
		{"character varying(10)", "character varying(3)", true},
		{"text", "character varying(255)", true},
		{"character varying(10)", "text", false},
		{"character(4)", "character varying(4)", true},
		{"character(4)", "text", true},
		{"character(4)", "character(8)", false},
		{"text", `"char"`, true},
		{"text", "numeric(5,2)", true},
		{"text", "numeric", false},
		{"text", "interval day", true},
		{"text", "timestamp(3) with time zone", true},
		{"text", "character varying(5)[]", true},
		{"text", "integer[]", false},
		{"double precision", "numeric", true},
		{"interval second(6)", "interval second(3)", true},
		{"interval day to second(6)", "interval day to second(3)", true},
		{"interval year", "interval year to month", false},
		{"interval", "interval year to month", true},
		{"timestamp with time zone", "timestamp without time zone", true},
		{"timestamp without time zone", "timestamp with time zone", false},
		{"json", "jsonb", true},
		{"jsonb", "json", false},
		{"character varying(10)[]", "character varying(3)[]", true},
		{"integer", "character varying(3)", false},
		{"bit(8)", "bit(4)", true},
		{"numeric(20,4)", "numeric(24,6)", false},
		{"numeric(20,4)", "numeric(20,2)", true},
		{"numeric(20,4)", "numeric(18,4)", true},
		{"numeric", "numeric(20,2)", true},
		{"numeric(20,2)", "numeric", false},
		{"bigint", "numeric(20,2)", true},
		{"bigint", "numeric(21,2)", false},
		{"integer", "bigint", false},
		{"bigint", "integer", true},
		{"numeric(10,2)", "bigint", true},
		{"double precision", "numeric(30,10)", true},
		{"double precision", "real", true},
		{"real", "double precision", false},
		{"integer", "double precision", false},
		{"bigint", "double precision", true},
		{"timestamp(6) with time zone", "timestamp(3) with time zone", true},
		{"timestamp with time zone", "timestamp(3) with time zone", true},
		{"timestamp(3) without time zone", "timestamp without time zone", false},
		{"timestamp with time zone", "date", true},
		{"timestamp without time zone", "time without time zone", true},
		{"date", "timestamp with time zone", false},
		{"text", "integer", false},
		{"text", "app.status", false},
		{"integer[]", "bigint", false},
		{"inet", "cidr", true},
		{"interval", "time without time zone", true},
		{"interval", "interval day", true},
		{"interval day to second", "interval", false},
		{"time with time zone", "time without time zone", true},
		{"numeric(9,0)", "integer", false},
		{"numeric(10,0)", "integer", true},
		{"numeric(18,0)", "bigint", false},
	} {
		t.Run(test.from+" to "+test.to, func(t *testing.T) {
			reason, lossy := lossyConversion(test.from, test.to)
			if lossy != test.lossy {
				t.Fatalf("lossyConversion = %v (%q), want %v", lossy, reason, test.lossy)
			}
			if lossy && reason == "" {
				t.Fatal("a lossy conversion has no reason")
			}
		})
	}
}
