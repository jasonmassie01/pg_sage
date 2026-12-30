//go:build !cgo

package validation

import "testing"

// Stateless parser refusal has no shared state or database interaction.
func TestNoParserNoValidation(t *testing.T) {
	if target, ok := Parse("ALTER TABLE a.b VALIDATE CONSTRAINT c"); ok || target != (Target{}) {
		t.Fatalf("target without parser %+v", target)
	}
}
