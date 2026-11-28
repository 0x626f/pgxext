package functional

import "testing"

func TestRejectsInvalidQualifiedName(t *testing.T) {
	_, err := NewView("public.users;drop").As("SELECT 1").BuildSQL()
	if err == nil {
		t.Fatal("expected invalid name error, got nil")
	}
}
