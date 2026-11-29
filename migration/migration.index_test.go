package migration

import (
	"errors"
	"testing"

	"github.com/0x626f/pgxext/repository"
)

func TestIndexBuildersKeepDescriptorsIndependent(t *testing.T) {
	base := Index(Key("name").Desc().NullsLast().Collate("pg_catalog.C")).Include("id").With("fillfactor", "80")
	first := base.With("deduplicate_items", "off").Build()
	first.Keys[0].Column = "changed"
	first.Include[0] = "changed"
	first.With["fillfactor"] = "90"
	second := base.Build()
	if second.Keys[0].Column != "name" || second.Include[0] != "id" || second.With["fillfactor"] != "80" || len(second.With) != 1 {
		t.Fatalf("builder storage shared: %+v", second)
	}
	if index := Index("id").Using(Hash).Build(); index.Method != repository.Hash {
		t.Fatalf("hash method = %q", index.Method)
	}
}

func TestIndexesRejectInvalidDeclarationsBeforeIO(t *testing.T) {
	for name, index := range map[string]TableIndex{
		"empty":                 Index().Build(),
		"invalid value":         Index(1).Build(),
		"unknown column":        Index("missing").Build(),
		"column and expression": Index(IndexKey{Column: "id", Expression: "id + 1"}).Build(),
		"nulls without unique":  Index("id").NullsNotDistinct().Build(),
		"unknown method":        Index("id").Using("invalid").Build(),
		"invalid identifier":    Index(Key("id").Ops("bad;sql")).Build(),
		"unknown include":       Index("id").Include("missing").Build(),
		"invalid parameter":     Index("id").With("bad;sql", "1").Build(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := newTableModel(indexedEntity{indexes: []TableIndex{index}}); !errors.Is(err, ErrInvalidEntity) {
				t.Fatalf("invalid index error = %v", err)
			}
		})
	}
}
