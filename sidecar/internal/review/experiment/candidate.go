package experiment

import (
	"context"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/sqlident"
)

var (
	ident    = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	evidence = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func (q Request) valid(db string) bool {
	return db != "" && db == q.Database && evidence.MatchString(q.EvidenceID) &&
		ident.MatchString(q.Schema) && !strings.HasPrefix(q.Schema, "pg_") &&
		q.Schema != "sage" && q.Schema != "information_schema" && ident.MatchString(q.Table) &&
		ident.MatchString(q.Column) && q.Target >= 1 && q.Target <= 1000 &&
		(q.Probe == NotNull || q.Probe == IntegerZero)
}

func (q Request) relation() string { return sqlident.Qualified(q.Schema, q.Table) }
func (q Request) column() string   { return sqlident.Ident(q.Column) }
func (q Request) analyze() string  { return "ANALYZE " + q.relation() + " (" + q.column() + ")" }

func (q Request) setting(target int) string {
	// Callers validate the target and the three identifiers at the boundary.
	sql, err := executor.SetColumnStatisticsSQL(q.Schema, q.Table, q.Column, target)
	if err != nil {
		return ""
	}
	return sql
}

// Candidate accepts the generator's exact forward and restore pair. Neither
// statement is executed from the supplied text.
func (r *Runner) Candidate(ctx context.Context, c candidate.Candidate) Result {
	q, prior, ok := r.bind(c)
	if !ok {
		return refusal("unsupported candidate or mismatched column and prior target")
	}
	return r.run(ctx, q, &prior)
}

func (r *Runner) bind(c candidate.Candidate) (Request, int, bool) {
	target := strings.Split(c.Target, ".")
	set, ok := executor.ParseSetColumnStatistics(c.ForwardSQL)
	restore, back := executor.ParseSetColumnStatistics(c.RollbackSQL)
	if r == nil || len(target) != 3 || !ok || !back || c.Generator != "planstability" ||
		c.ActionType != executor.ActionTypeSetColumnStatistics || len(c.EvidenceIDs) == 0 ||
		c.ID != candidate.NewID(c.Generator, c.Kind, c.Target, c.ForwardSQL) {
		return Request{}, 0, false
	}
	q := Request{Database: r.Database, Schema: target[0], Table: target[1], Column: target[2],
		Target: set.Target, EvidenceID: c.ID}
	switch c.Kind {
	case "null_cliff":
		q.Probe = NotNull
	case "skew_cliff":
		q.Probe = IntegerZero
	}
	return q, restore.Target, q.valid(r.Database) && c.ForwardSQL == q.setting(q.Target) &&
		c.RollbackSQL == q.setting(restore.Target)
}

func draft(q Request, s State) *Proposal {
	return &Proposal{
		Prior: s,
		Set: Operation{ActionType: executor.ActionTypeSetColumnStatistics, SQL: q.setting(q.Target),
			RequiresApproval: true, StatementMS: 2000, LockMS: 500},
		Refresh: Operation{ActionType: "analyze_table", SQL: q.analyze(),
			RequiresApproval: true, StatementMS: 5000, LockMS: 500},
		Restore:     q.setting(s.Target),
		Alternative: "Refresh the existing target alone if stale statistics explain the error.",
		Prerequisites: "Operator only. Recheck ownership, relation identity, column and prior " +
			"target. Require separate approval and a maintenance window for each operation. " +
			"Abort on drift, contention or resource limits.",
		Verification: "Read back the target. After a separately approved column ANALYZE, " +
			"verify lower row-estimate error on representative predicates and check all " +
			"protected workloads for latency or plan regressions.",
		RecoveryLimit: "Restore only on the same object with the expected post-change target. " +
			"Restoring the target cannot restore planner statistics, plans or completed work.",
	}
}
