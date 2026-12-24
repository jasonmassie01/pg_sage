package experiment

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

const maxHeapBytes = 64 << 20
const profile = "column_statistics_v1"

// A local concurrency ceiling supplements the durable fleet clone quota.
// The investigation coordinator owns the cross-process database claim.
var active sync.Map

func refusal(why string) Result {
	now := time.Now().UTC()
	result := Result{Status: "advisory", Reason: why, Profile: profile, CloneState: "not_started",
		StartedAt: now, CompletedAt: now}
	result.Digest = result.digest()
	return result
}

// Run never applies a change outside the rollback-only clone transaction.
func (r *Runner) Run(ctx context.Context, q Request) Result {
	return r.run(ctx, q, nil)
}

func (r *Runner) run(ctx context.Context, q Request, prior *int) (result Result) {
	if r == nil || !r.Approved {
		return refusal("no approved isolated statistics experiment")
	}
	if !q.valid(r.Database) {
		return refusal("unsupported statistics request or evidence scope")
	}
	if r.MaxAge <= 0 || r.Timeout <= 0 {
		return refusal("missing clone age or time budget")
	}
	if ctx.Err() != nil {
		return refusal("experiment cancelled before provisioning")
	}
	p, ok := r.Provider.(*clone.ReceiptingProvider)
	if !ok || p == nil || r.Production == nil {
		return refusal("requires a live source and a dedicated provider with clone receipts")
	}
	if _, busy := active.LoadOrStore(r.Database, true); busy {
		return refusal("a statistics experiment is already active for this database")
	}
	defer active.Delete(r.Database)
	limit := min(r.Timeout, 2*time.Minute)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	result = Result{Status: "advisory", Request: q, Profile: profile,
		CloneState: "not_started", StartedAt: time.Now().UTC()}
	result.Budget = Budget{TotalMS: limit.Milliseconds(), MaxAgeMS: r.maxAge().Milliseconds(),
		MaxHeapBytes: maxHeapBytes, StatementMS: 5000, LockMS: 500}
	result.Fidelity.Limits = "Catalog type, target, version, size and cardinality checks " +
		"cannot prove identical data, plan settings or traffic. One synthetic predicate " +
		"measures estimate error only. Sampling varies and no latency gain is implied."
	defer func() {
		if !result.Cleaned || ctx.Err() != nil {
			result.Proposal = nil
		}
		if ctx.Err() != nil && result.Reason != cleanupFailed {
			result.Reason = "experiment cancelled or exceeded its time budget"
		}
		result.CompletedAt = time.Now().UTC()
		result.Digest = result.digest()
	}()
	result.Reason = r.prepare(ctx, p, limit, prior, &result)
	if result.Reason == "" {
		result.Reason = r.execute(ctx, p, &result)
	}
	return result
}

func (r *Runner) prepare(ctx context.Context, p *clone.ReceiptingProvider, limit time.Duration,
	prior *int, out *Result) string {
	cost, err := p.RehearsalBudget(ctx, limit)
	if err != nil {
		return "provider lacks a dedicated clone, receipt lifetime or cost approval"
	}
	out.Cost = cost
	age, err := p.SnapshotAge(ctx)
	if err != nil || age < 0 || age > r.maxAge() {
		return "clone snapshot is stale or age unavailable"
	}
	s, err := source(ctx, r.Production, out.Request)
	if err != nil {
		return "source cannot establish a safe, analyzed, owned integer column"
	}
	out.Fidelity.Source = s
	if prior != nil && *prior != s.Target {
		return "candidate prior differs from the live target"
	}
	if s.Target == 0 || out.Request.Target <= s.effective() {
		return "statistics target is disabled or proposed value is not an increase"
	}
	if !s.bounded() {
		return "table size or statistics exceed the experiment budget"
	}
	return ""
}

func (r *Runner) maxAge() time.Duration { return min(r.MaxAge, 24*time.Hour) }

const cleanupFailed = "clone cleanup or receipt closure failed. Inspect receipt before retrying."

func (r *Runner) execute(ctx context.Context, p *clone.ReceiptingProvider,
	out *Result) (why string) {
	// A timeout can outlive the call. Only confirmed teardown clears the check.
	out.CloneState = "check_receipt"
	cl, err := p.Create(ctx, clone.CloneSpec{IncludeData: true,
		TargetSizeHintBytes: out.Fidelity.Source.Bytes})
	if err != nil {
		return "could not create a receipted data clone. Check provider limits and cleanup."
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := p.Destroy(clean, cl); err != nil {
			why = cleanupFailed
			return
		}
		out.Cleaned, out.CloneState = true, "cleaned"
	}()
	if id, ok := p.ReceiptOf(cl.ID); ok && id > 0 {
		out.ReceiptID, out.ReceiptText = id, strconv.FormatInt(id, 10)
	}
	rec, err := p.ActiveRehearsal(ctx, cl.ID)
	if err != nil || *rec.Estimate != out.Cost {
		return "clone receipt or approved cost changed"
	}
	out.Fidelity.Snapshot = cl.CreatedFrom.UTC()
	age := time.Since(cl.CreatedFrom)
	if age < 0 || age > r.maxAge() {
		return "created clone has a stale or unknown snapshot"
	}
	if why = r.rehearse(ctx, cl, out); why != "" {
		return why
	}
	current, err := source(ctx, r.Production, out.Request)
	if err != nil {
		return sourceDrifted
	}
	if why := driftReason(out.Fidelity.Source, current); why != "" {
		return why
	}
	if _, err := p.ActiveRehearsal(ctx, cl.ID); err != nil ||
		time.Since(cl.CreatedFrom) > r.maxAge() {
		return "clone receipt or snapshot expired during the experiment"
	}
	if why := outcomeReason(out); why != "" {
		return why
	}
	out.Proposal = draft(out.Request, *current)
	return "clone estimate error improved. Advisory draft only. Production approvals are separate."
}

const sourceDrifted = "source identity, scope or prior state drifted during the experiment"

// driftReason compares the live source after the run with before.
// Identity and the prior setting must not move. Ordinary writes and
// autoanalyze move the heap size and reltuples, which get the same 5%
// bound as clone fidelity; a bulk load or truncation still refuses.
func driftReason(before, after *State) string {
	b, a := *before, *after
	b.Rows, b.Bytes, a.Rows, a.Bytes = 0, 0, 0, 0
	if b != a {
		return sourceDrifted
	}
	if !sizeWithin(before, after) {
		return fmt.Sprintf("source table changed by over 5%% during the experiment: "+
			"%.0f vs %.0f rows, %d vs %d bytes", before.Rows, after.Rows, before.Bytes,
			after.Bytes)
	}
	return ""
}

// outcomeReason refuses a draft for a measurement that showed nothing.
func outcomeReason(out *Result) string {
	if out.After != nil && out.After.Actual == 0 {
		return "the probe matched no rows on the clone, so the experiment is inconclusive"
	}
	if !improved(out) {
		return "no material improvement over both baseline and control refresh"
	}
	return ""
}

func improved(out *Result) bool {
	delta := min(out.Before.ErrorRows, out.Control.ErrorRows)
	return out.After.Actual > 0 && delta >= 10 && 5*out.After.ErrorRows <= 4*delta
}
