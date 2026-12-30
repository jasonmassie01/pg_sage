package upgradecheck

import "testing"

// Real catalogs, isolated fixture. The same object still has its original
// input type after the rename. Names that used to denote it do not.
// Cancellation, empty data and partial reads are in the companion object tests.
func TestPG19ObjectsNetworkNames(t *testing.T) {
	d, older := objectSource(t)
	if !older {
		return
	}
	d.exec(t, "CREATE SCHEMA net", "CREATE EXTENSION btree_gist WITH SCHEMA net",
		"CREATE TABLE routes(i int, a inet, b cidr)",
		"CREATE INDEX number ON routes USING gist(i)",
		"CREATE INDEX native_route ON routes USING gist(a inet_ops)")
	requireObjects(t, d, Pass, 0)
	d.exec(t, "CREATE INDEX route_a ON routes USING gist(a net.gist_inet_ops)",
		"CREATE INDEX route_b ON routes USING gist(b net.gist_cidr_ops)")
	requireObjects(t, d, Block, 2, "btree_gist")
	d.exec(t, "ALTER OPERATOR CLASS net.gist_inet_ops USING gist RENAME TO route_inet_ops",
		"ALTER OPERATOR CLASS net.gist_cidr_ops USING gist RENAME TO route_cidr_ops")
	requireObjects(t, d, Block, 2, "btree_gist")
}
