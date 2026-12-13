package testdb

import (
	"errors"
	"strings"
	"testing"
)

// LocksReadFirst runs on PostgreSQL's own plans in the tests of the
// statements it guards; these pin its rules with plans shaped like the
// ones PostgreSQL 14 and 18 make of those statements and of the wrong
// versions of them. No concurrent-access test: the check is a pure
// function of the plan it is given.

func fscan(parent, alias, call string) PlanNode {
	name, _, _ := strings.Cut(call, "(")
	return PlanNode{NodeType: "Function Scan", Parent: parent, Alias: alias,
		Function: name, FunctionCall: call}
}

func pnode(typ, parent string, kids ...PlanNode) PlanNode {
	return PlanNode{NodeType: typ, Parent: parent, Plans: kids}
}

func lockScan(parent string) PlanNode { return fscan(parent, "l", "pg_lock_status()") }

func holderRead(parent string) PlanNode {
	return fscan(parent, "la", "pg_stat_get_activity(l.pid)")
}

func everyoneRead(parent string) PlanNode {
	return fscan(parent, "s", "pg_stat_get_activity(NULL::integer)")
}

func TestLocksReadFirst_AcceptsLockFirstPlans(t *testing.T) {
	for name, plan := range map[string]PlanNode{
		// pendingLocksSQL: CROSS JOIN LATERAL pg_stat_get_activity(l.pid).
		"lateral per waiter": pnode("Aggregate", "",
			pnode("Nested Loop", "Outer",
				pnode("Nested Loop", "Outer", pnode("Index Scan", "Outer"), lockScan("Inner")),
				holderRead("Inner"))),
		// The clone-family reads: HAVING EXISTS per holder, then UNION ALL
		// every client session's statement.
		"per holder, then every session": pnode("Append", "",
			pnode("Unique", "Member", pnode("Nested Loop", "Outer",
				pnode("GroupAggregate", "Outer", pnode("Seq Scan", "InitPlan"),
					pnode("Sort", "Outer", lockScan("Outer")), holderRead("SubPlan")),
				pnode("Hash Join", "Inner"))),
			pnode("Nested Loop", "Member", everyoneRead("Outer"), pnode("Seq Scan", "Inner"))),
	} {
		if err := LocksReadFirst(plan); err != nil {
			t.Errorf("%s: %v\n%s", name, err, plan)
		}
	}
}

func lockScanWith(kids ...PlanNode) PlanNode {
	n := lockScan("Outer")
	n.Plans = kids
	return n
}

func TestLocksReadFirst_RejectsPlansThatMayReadActivityFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan PlanNode
		want string
	}{
		{"left join to pg_stat_activity", pnode("Aggregate", "",
			pnode("Hash Right Join", "Outer", everyoneRead("Outer"),
				pnode("Hash", "Inner", lockScan("Outer")))),
			"pg_stat_get_activity(NULL::integer) meets the pg_locks read under Hash Right Join"},
		{"inner join, activity probed first", pnode("Hash Join", "", everyoneRead("Outer"),
			pnode("Hash", "Inner", lockScan("Outer")), holderRead("SubPlan")),
			"under Hash Join"},
		{"every session read in the first branch", pnode("Append", "",
			pnode("Nested Loop", "Member", everyoneRead("Outer"), pnode("Seq Scan", "Inner")),
			pnode("Nested Loop", "Member", lockScan("Outer"), holderRead("Inner"))),
			"meets the pg_locks read under Append"},
		{"every session read in an InitPlan of the Append", pnode("Append", "",
			pnode("Nested Loop", "Member", lockScan("Outer"), holderRead("Inner")),
			everyoneRead("InitPlan")),
			"meets the pg_locks read under Append"},
		{"read by another relation's pid", pnode("Nested Loop", "", lockScan("Outer"),
			pnode("Nested Loop", "Inner", pnode("Seq Scan", "Outer"),
				fscan("Inner", "la", "pg_stat_get_activity(x.pid)"))),
			"pg_stat_get_activity(x.pid) meets the pg_locks read under Nested Loop"},
		{"progress view beside the lock read", pnode("Nested Loop", "",
			pnode("Nested Loop", "Outer", lockScan("Outer"), holderRead("Inner")),
			fscan("Inner", "p", "pg_stat_get_progress_info('VACUUM'::text)")),
			"pg_stat_get_progress_info('VACUUM'::text) meets the pg_locks read"},
		{"activity read in the lock scan's InitPlan", pnode("Nested Loop", "",
			lockScanWith(everyoneRead("InitPlan")), holderRead("Inner")),
			"one inside the other"},
		{"no holder read by its pid", pnode("Append", "",
			pnode("Unique", "Member", lockScan("Outer")),
			pnode("Nested Loop", "Member", everyoneRead("Outer"))),
			"no lock holder's activity is read by its pid (pg_stat_get_activity(l.pid))"},
		{"no lock read", pnode("Aggregate", "", everyoneRead("Outer")),
			"reads pg_locks 0 times, want once"},
		{"two lock reads", pnode("Append", "",
			pnode("Nested Loop", "Member", lockScan("Outer"), holderRead("Inner")),
			pnode("Nested Loop", "Member", lockScan("Outer"), holderRead("Inner"))),
			"reads pg_locks 2 times, want once"},
		{"empty plan", PlanNode{}, "reads pg_locks 0 times"},
	} {
		err := LocksReadFirst(tc.plan)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one containing %q\n%s", tc.name, err, tc.want, tc.plan)
		}
	}
}

// lateralPlan is pendingLocksSQL's plan as PostgreSQL writes it, trimmed.
const lateralPlan = `[{"Plan": {"Node Type": "Aggregate", "Plans": [
  {"Node Type": "Nested Loop", "Parent Relationship": "Outer", "Plans": [
    {"Node Type": "Function Scan", "Parent Relationship": "Outer",
     "Function Name": "pg_lock_status", "Schema": "pg_catalog", "Alias": "l",
     "Function Call": "pg_lock_status()"},
    {"Node Type": "Function Scan", "Parent Relationship": "Inner",
     "Function Name": "pg_stat_get_activity", "Schema": "pg_catalog", "Alias": "a",
     "Function Call": "pg_stat_get_activity(l.pid)"}]}]}}]`

// joinedPlan is the same count joined to pg_stat_activity.
const joinedPlan = `[{"Plan": {"Node Type": "Aggregate", "Plans": [
  {"Node Type": "Hash Join", "Parent Relationship": "Outer", "Plans": [
    {"Node Type": "Function Scan", "Parent Relationship": "Outer",
     "Function Name": "pg_stat_get_activity", "Alias": "s",
     "Function Call": "pg_stat_get_activity(NULL::integer)"},
    {"Node Type": "Hash", "Parent Relationship": "Inner", "Plans": [
      {"Node Type": "Function Scan", "Parent Relationship": "Outer",
       "Function Name": "pg_lock_status", "Alias": "l",
       "Function Call": "pg_lock_status()"}]}]}]}}]`

func TestAssertLocksReadFirst(t *testing.T) {
	q := &scriptedQuerier{scan: rawPlan(lateralPlan)}
	ok := &recordingTB{TB: t}
	AssertLocksReadFirst(ok, q, "SELECT $1", 7)
	if ok.fatal != "" {
		t.Fatalf("lock-first plan failed: %s", ok.fatal)
	}
	if q.sql != "EXPLAIN (VERBOSE, FORMAT JSON) SELECT $1" || len(q.args) != 1 ||
		q.args[0] != 7 {
		t.Fatalf("sent %q %v", q.sql, q.args)
	}
	joined := &recordingTB{TB: t}
	AssertLocksReadFirst(joined, &scriptedQuerier{scan: rawPlan(joinedPlan)}, "SELECT 1")
	if !strings.Contains(joined.fatal, "meets the pg_locks read under Hash Join") ||
		!strings.Contains(joined.fatal, "Function Scan pg_stat_get_activity(NULL::integer)") {
		t.Fatalf("joined plan: failure %q, want the join and the rendered plan", joined.fatal)
	}
	down := &recordingTB{TB: t}
	refused := errors.New("connection refused")
	AssertLocksReadFirst(down, &scriptedQuerier{
		scan: func(...any) error { return refused }}, "SELECT 1")
	if !strings.Contains(down.fatal, "explain the lock read") ||
		!strings.Contains(down.fatal, "connection refused") {
		t.Fatalf("explain error: failure %q, want it named", down.fatal)
	}
}
