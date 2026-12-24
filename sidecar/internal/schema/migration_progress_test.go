package schema

import "testing"

func TestMigrationProgressIsContextLocal(t *testing.T) {
	base := t.Context()
	var step, total int
	prepare := WithProgress(base, func(n, max int) { step, total = n, max })
	reportProgress(prepare, 100, 216)
	reportProgress(base, 1, 2)
	if step != 100 || total != 216 {
		t.Fatalf("progress shared across databases: %d/%d", step, total)
	}
}
