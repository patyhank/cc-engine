package app

import "testing"

func TestToggleExclusive(t *testing.T) {
	var a, b, c bool
	all := []*bool{&a, &b, &c}
	toggleExclusive(&a, all...)
	if !a || b || c {
		t.Fatalf("open a: %v %v %v", a, b, c)
	}
	toggleExclusive(&b, all...)
	if a || !b || c {
		t.Fatalf("open b closes a: %v %v %v", a, b, c)
	}
	toggleExclusive(&b, all...)
	if a || b || c {
		t.Fatalf("toggle b closes all: %v %v %v", a, b, c)
	}
}
