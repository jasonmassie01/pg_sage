package executor

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/rolework"
	"github.com/pg-sage/sidecar/internal/sqlident"
	"github.com/pg-sage/sidecar/internal/verify"
)

const (
	ActionTypeRoleMemory = "promote_role_work_mem"
	metricRoleSpills     = "role_spill_bytes_per_call"
)

var roleMemoryPattern = regexp.MustCompile(`(?is)^ALTER\s+ROLE\s+` + roleIdent +
	`\s+IN\s+DATABASE\s+` + roleIdent + `\s+(?:SET\s+work_mem\s*(?:=|\s+TO)\s*` +
	`'([1-9][0-9]{0,9}(?:kB|MB|GB)?)'|RESET\s+work_mem)\s*;?$`)

func roleMemoryStmt(m []string) (roleBudgetStmt, bool) {
	s := roleBudgetStmt{Role: sqlident.Unquote(m[1]), Database: sqlident.Unquote(m[2]), Name: "work_mem",
		Value: m[3], Reset: m[3] == ""}
	if s.Role == "" || s.Database == "" || bareKeyword(m[1]) || len(s.Role) > 63 || len(s.Database) > 63 {
		return roleBudgetStmt{}, false
	}
	_, ok := rolework.Kilobytes(strings.ReplaceAll(s.Value, "KB", "kB"))
	return s, s.Reset || ok
}

func (e *Executor) WithRoleMemory(bytes func() int64) { e.roleMemory = bytes }

func (e *Executor) approveRoleMemory(ctx context.Context, s roleBudgetStmt) (rolework.Proposal, error) {
	if e.roleMemory == nil || e.pool == nil || e.cfg == nil || e.cfg.Analyzer.WorkMemPromotionThreshold <= 0 || s.Reset {
		return rolework.Proposal{}, fmt.Errorf("%w: role memory requires a measured increase",
			ErrRoleBudgetRefused)
	}
	p, ok, err := rolework.Read(ctx, e.pool, e.roleMemory(), e.cfg.Tuner.WorkMemMaxMB)
	if err != nil {
		return p, fmt.Errorf("%w: cannot confirm role spills: %w", ErrRoleBudgetRefused, err)
	}
	if !ok || p.Role != s.Role || p.Database != s.Database || s.Value != fmt.Sprintf("%dMB", p.MB) {
		return p, fmt.Errorf("%w: the role, RAM cap or daily spill evidence changed. "+
			"Check the workload again before changing work_mem", ErrRoleBudgetRefused)
	}
	return p, nil
}

func (e *Executor) captureRoleMemory(ctx context.Context, c *configChange) error {
	p, err := e.approveRoleMemory(ctx, c.role)
	if err != nil {
		return err
	}
	if p.Undo() != c.rollbackSQL {
		return fmt.Errorf("%w: prior work_mem changed", ErrConfigPrior)
	}
	c.outcome = &outcomeBaseline{Metric: metricRoleSpills, RoleOID: p.OID, Statements: p.Queries,
		At: e.databaseNow(ctx, "role spill baseline"), Counters: map[string]float64{
			"daily_bytes": float64(p.Bytes), "daily_calls": float64(p.Calls),
			"bytes": float64(p.TotalBytes), "calls": float64(p.TotalCalls),
			"epoch": float64(p.Epoch), "dealloc": float64(p.Dealloc), "role": float64(p.OID)}}
	return nil
}

func judgeRoleSpills(b outcomeBaseline, after map[string]float64, elapsed time.Duration) metricJudgement {
	before, present := counters(b.Counters, "bytes", "calls", "epoch", "dealloc", "role",
		"daily_bytes", "daily_calls")
	now, read := counters(after, "bytes", "calls", "epoch", "dealloc", "role")
	if !present || !read || before[2] != now[2] || before[3] != now[3] || before[4] != now[4] ||
		now[0] < before[0] || now[1] < before[1] || before[5] <= 0 || before[6] <= 0 {
		return insufficient("The role or its statement counters changed. No effect credited.", true)
	}
	if now[1] == before[1] || elapsed < 24*time.Hour {
		return insufficient("Waiting for calls to the same statements over a full day.", false)
	}
	old := before[5] / before[6]
	calls := now[1] - before[1]
	bytes := now[0] - before[0]
	perCall := bytes / calls
	change := 100 * (perCall/old - 1)
	j := metricJudgement{Before: old, After: perCall, ObservedPct: &change}
	const reconnect = " Programs with open connections see the new value only after reconnecting."
	switch {
	// Cross-multiply before dividing. Dividing first can turn exactly
	// 1.5 times the prior rate into a one-ULP miss.
	case 2*bytes*before[6] <= before[5]*calls:
		j.Verdict, j.Reason = verify.OutcomeImproved, "Temporary bytes per call fell by at least half."
	case 2*bytes*before[6] >= 3*before[5]*calls &&
		(bytes-(1<<30))*before[6] >= before[5]*calls:
		j.Verdict, j.Reason = verify.OutcomeRegressed,
			"Temporary bytes per call rose by at least half and added at least 1 GiB."
	case elapsed < 48*time.Hour:
		j.Verdict, j.Reason = verify.OutcomeInsufficient, "Measure for another day."+reconnect
	default:
		j.Verdict, j.Reason = verify.OutcomeNeutral, "No clear effect. Keep the setting."+reconnect
	}
	return j
}
