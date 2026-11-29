package migration

import (
	"errors"
	"slices"
	"testing"
)

func TestEnumDeclarationsMergeInlineLabelsAndOwnTheirValues(t *testing.T) {
	values := []string{"START", "OPEN"}
	enum := Enum("app.state", values...)
	values[0] = "changed"
	returned := enum.Values()
	returned[0] = "changed again"
	model, err := newTableModel(modelEntity{})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeTypes([]IType{enum, Enum("app.state", "OPEN")}, []tableModel{model})
	if err != nil || len(merged) != 1 || !slices.Equal(merged[0].labels, []string{"START", "OPEN", "CLOSED"}) {
		t.Fatalf("merged = %+v, %v", merged, err)
	}
	for _, invalid := range []IType{nil, (*enumType)(nil), Enum("bad.name.extra", "A"), Enum("app.state", "")} {
		if _, err := mergeTypes([]IType{invalid}, nil); !errors.Is(err, ErrInvalidTag) {
			t.Fatalf("invalid enum error = %v", err)
		}
	}
}
