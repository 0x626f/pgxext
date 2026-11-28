package migration

import (
	"errors"
	"slices"
	"testing"
)

func TestParseTagReadsOptionsAndEnumLiterals(t *testing.T) {
	tag, err := parseTag("type:status[ACTIVE, 'INACTIVE',BLOCKED]; default:'a;b'; check:status <> 'BLOCKED'; unique; null")
	if err != nil {
		t.Fatalf("parseTag: %v", err)
	}
	if tag.enum == nil || tag.enum.name != "status" || !slices.Equal(tag.enum.labels, []string{"ACTIVE", "INACTIVE", "BLOCKED"}) {
		t.Fatalf("enum = %+v, want status[ACTIVE INACTIVE BLOCKED]", tag.enum)
	}
	if tag.defaultSQL != "'a;b'" || tag.check != "status <> 'BLOCKED'" || !tag.unique || !tag.nullable {
		t.Fatalf("tag = %+v", tag)
	}

	tag, err = parseTag("type:numeric(78,0)[];references:custody.wallets(id);on_delete:set  null")
	if err != nil {
		t.Fatalf("parseTag: %v", err)
	}
	if tag.sqlType != "numeric(78,0)[]" || tag.enum != nil {
		t.Fatalf("type = %q, enum = %+v; want an array type", tag.sqlType, tag.enum)
	}
	if tag.references == nil || tag.references.table != "custody.wallets" || !slices.Equal(tag.references.columns, []string{"id"}) || tag.references.onDelete != "SET NULL" {
		t.Fatalf("references = %+v", tag.references)
	}
}

func TestParseTagRejectsInvalidOptions(t *testing.T) {
	for name, tag := range map[string]string{
		"unknown option":       "primary",
		"flag with value":      "pk:true",
		"option without value": "default",
		"repeated enum label":  "type:status[A,A]",
		"enum name":            "type:Status[A]",
		"type characters":      "type:text; DROP",
		"type modifier sql":    "type:numeric(1) OR (true)",
		"type word sql":        "type:int or true",
		"reference shape":      "references:wallets",
		"referential action":   "references:wallets(id);on_delete:explode",
		"action without key":   "on_delete:cascade",
		"null and pk":          "pk;null",
		"identity default":     "identity;default:1",
		"was identifier":       "was:Old",
		"force and soft":       "force;soft",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseTag(tag); !errors.Is(err, ErrInvalidTag) {
				t.Fatalf("parseTag(%q) err = %v, want ErrInvalidTag", tag, err)
			}
		})
	}
}

func TestParseTagReadsForceAndSoft(t *testing.T) {
	if tag, err := parseTag("type:varchar(3);force"); err != nil || !tag.force {
		t.Fatalf("force = %+v, %v", tag, err)
	}
	if tag, err := parseTag("soft"); err != nil || tag.force {
		t.Fatalf("soft = %+v, %v", tag, err)
	}
}
