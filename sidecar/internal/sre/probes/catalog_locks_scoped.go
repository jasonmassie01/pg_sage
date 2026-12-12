package probes

import (
	"strings"
)

// databaseLockGraphVersion labels the scoped variant's evidence: one more
// than the lock_graph version it rewrites (v3_database was the scoped v2).
const databaseLockGraphVersion = "v4_database"

// Retain local waiters and local blocker evidence. A blocker outside this
// database supplies only a boolean denial, never its PID or session fields.
// The runner turns that sentinel into unavailable evidence, not healthy absence.
// Each rewrite must find its text in lockGraphSQL: one that no longer does
// would leave the blocker unscoped, so the package refuses to start.
var databaseLockGraphSQL = func() string {
	s := lockGraphSQL
	for _, r := range [][2]string{
		{"e.edge_blocker AS blocker_pid",
			"CASE WHEN e.edge_blocker = 0 THEN 0 ELSE b.pid END AS blocker_pid"},
		{"LEFT JOIN activity b ON b.pid = e.edge_blocker AND e.edge_blocker <> 0",
			"LEFT JOIN activity b ON b.pid = e.edge_blocker AND e.edge_blocker <> 0" +
				" AND b.datid = " + currentDatabaseOID},
		{"b.query_id AS blocker_query_id", "b.query_id AS blocker_query_id, " +
			"(e.edge_blocker <> 0 AND b.pid IS NULL) AS _outside_scope"},
	} {
		if strings.Count(s, r[0]) != 1 {
			panic("probes: lock_graph SQL lacks the scoped rewrite target " + r[0])
		}
		s = strings.Replace(s, r[0], r[1], 1)
	}
	return s
}()
