package decide

import "testing"

// Pure policy classification. The reader package proves actual server locks.
func TestReaderEightPolicy(t *testing.T) {
	t.Parallel()
	const build = "CREATE INDEX CONCURRENTLY ix ON app.orders(id)"
	requireClass(t, CapDDLLocking,
		"BEGIN; "+build+"; COMMIT",
		"CREATE OR REPLACE VIEW app.live AS SELECT id FROM app.orders",
		"CREATE INDEX concurrently$orders ON app.orders(id)",
		"CREATE TABLE app.orders(id int); CREATE INDEX CONCURRENTLY ix ON app.orders(x)",
	)
	requireClass(t, CapDDLAdditive, build, "CREATE VIEW app.live AS SELECT id FROM app.orders",
		"CREATE TABLE app.orders(id int); "+build)
}
