package schema

import "testing"

// Positions are zero-based in migrationSteps, which excludes some standalone
// ledger entries. Pin names, order and DDL without making a future append
// look like a rewrite. This is a stateless check of the migration manifest.
func requireMigrationOrder(t *testing.T, steps []migrationStep, first int, names ...string) {
	t.Helper()
	if first < 0 || len(steps) < first+len(names) {
		t.Fatalf("cannot read %d migrations at offset %d of %d", len(names), first, len(steps))
	}
	sums, _ := goldenChecksums(t)
	for i, name := range names {
		got := steps[first+i]
		if got.name != name || got.sql == "" || stepChecksum(got.sql) != sums[name] {
			t.Fatalf("migration %d = %s, expected pinned %s and its SQL", first+i, got.name, name)
		}
	}
}

func pinnedMigration(t *testing.T, index int, name string) migrationStep {
	t.Helper()
	steps := migrationSteps()
	requireMigrationOrder(t, steps, index, name)
	return steps[index]
}
