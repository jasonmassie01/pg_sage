package decide

import "testing"

// Static policy requires the same name and payload evidence as offline review.
// The migration package tests the catalog and lock behavior independently.
func TestReaderIndexEvidencePolicy(t *testing.T) {
	t.Parallel()
	const create = "CREATE TABLE app.orders(id int, region int);"
	const build = "CREATE INDEX CONCURRENTLY ix ON app.orders(id)"
	requireClass(t, CapDDLLocking, create+build+";"+build,
		"CREATE TABLE app.ix(a int);"+build)
	requireClass(t, CapDDLAdditive, build+" INCLUDE (id)", create+build+" INCLUDE (region)",
		"CREATE TABLE archive.ix(a int);"+build)
}
