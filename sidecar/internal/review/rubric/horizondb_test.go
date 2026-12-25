package rubric

import (
	"strings"
	"testing"
)

// No shared state. A platform label must round-trip the validator exactly.
func TestHorizonDBRubricPlatform(t *testing.T) {
	r := validRubric()
	check := &r.Dimensions[0].Checks[0]
	check.Platforms = []string{"horizondb"}
	if err := r.Validate(); err != nil || check.Platforms[0] != "horizondb" {
		t.Fatalf("valid provider rejected or changed: %v", err)
	}
	check.Platforms = []string{"horizondb.invalid"}
	if err := r.Validate(); err == nil || !strings.Contains(err.Error(), "unknown platform") {
		t.Fatalf("bad platform error: %v", err)
	}
}
