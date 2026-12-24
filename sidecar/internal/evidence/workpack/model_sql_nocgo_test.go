//go:build !cgo

package workpack

import (
	"strings"
	"testing"
)

func TestHashedSQLNoScanner(t *testing.T) {
	m := hashed(t, modelFixture(t))
	var idx Indexes
	decodeModel(t, m, fileIndexes, &idx)
	out := idx.Indexes[0].Definition
	if !strings.HasPrefix(out, "SQL omitted") {
		t.Fatalf("no-scanner fallback failed to mark omitted SQL: %q", out)
	}
	for _, alias := range strings.Fields(strings.TrimPrefix(out, "SQL omitted")) {
		if _, ok := m.Pseudonyms[alias]; !ok {
			t.Errorf("no-scanner fallback emitted a non-catalogue token: %q", alias)
		}
	}
}
