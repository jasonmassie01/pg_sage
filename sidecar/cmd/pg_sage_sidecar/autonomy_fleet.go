package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/earned/packetreview"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/rollout"
	"github.com/pg-sage/sidecar/internal/verify"
)

// autonomyAPIDeps wires the autonomy routes: the ledgers, game days and,
// with a fleet and a control database, the fleet canary.
func autonomyAPIDeps(mgr *fleet.DatabaseManager, control *pgxpool.Pool) *api.AutonomyDeps {
	ledgers := processAutonomy()
	deps := &api.AutonomyDeps{Ledgers: ledgers.registry, GameDays: ledgers.gameDays,
		LocalBench: ledgers.localBenches, FastElevation: cfg.LoweredElevation(),
		BenchVerifier: uploadBenchVerifier()}
	if mgr == nil || control == nil {
		return deps
	}
	opts := rollout.CanaryOptions{KeepUnmeasured: true, CanaryInstances: 1, RegressionLimitPct: 10,
		StageWait: 24 * time.Hour,
		Log:       func(format string, args ...any) { logWarn("rollout", format, args...) }}
	if cfg != nil {
		c := cfg.SRE.Autonomy.Canary
		opts.CanaryInstances, opts.RegressionLimitPct = c.CanaryInstances, c.RegressionLimitPct
		opts.StageWait = time.Duration(c.StageWaitHours) * time.Hour
	}
	svc, err := rollout.NewCanaryService(fleetCanaryResolver(mgr),
		rollout.NewPostgresRunStore(control), opts)
	if err != nil {
		logError("rollout", "fleet canary unavailable: %v", err)
		return deps
	}
	deps.Canary = svc
	return deps
}

// uploadBenchVerifier verifies signed bench uploads with the process's
// release verifier (benches-09); nil, so signed uploads are refused, when
// the embedded trusted root cannot be loaded.
func uploadBenchVerifier() api.BenchVerifier {
	v, err := benchVerifier()
	if err != nil {
		logWarn("autonomy", "signed bench uploads are off: %v", err)
		return nil
	}
	return v
}

func fleetCanaryResolver(mgr *fleet.DatabaseManager) rollout.TargetResolver {
	return func(database string) (rollout.CanaryTarget, error) {
		inst := mgr.GetInstance(database)
		if inst == nil || inst.Pool == nil {
			return nil, fmt.Errorf("database %q is not in the fleet", database)
		}
		return fleetCanaryTarget{inst: inst}, nil
	}
}

// fleetCanaryTarget is one fleet database: its action log, verification,
// recommendations and executor (the operator-approved path, gated).
type fleetCanaryTarget struct{ inst *fleet.DatabaseInstance }

// A fleet database measures its effect and records its tier-4 ladder.
var (
	_ rollout.EffectReader        = fleetCanaryTarget{}
	_ rollout.FleetLadderRecorder = fleetCanaryTarget{}
)

func (t fleetCanaryTarget) Name() string { return t.inst.Name }

// SourceAction reads an executed action and its verification verdict.
func (t fleetCanaryTarget) SourceAction(ctx context.Context, actionLogID int64) (
	rollout.SourceAction, error) {
	var a rollout.SourceAction
	err := t.inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT l.sql_executed,
		COALESCE(l.rollback_sql, ''), l.action_type, l.outcome, COALESCE(v.verdict, '')
		FROM sage.action_log l LEFT JOIN sage.verification v ON v.id = l.verification_id
		WHERE l.id = $1`, actionLogID).Scan(&a.SQL, &a.RollbackSQL, &a.ActionType,
		&a.Outcome, &a.Verification)
	if err != nil {
		return rollout.SourceAction{}, fmt.Errorf("read action %d on %s: %w", actionLogID,
			t.inst.Name, err)
	}
	return a, nil
}

// MatchingFinding finds an open recommendation of the same statement
// (whitespace, case and a trailing semicolon aside).
func (t fleetCanaryTarget) MatchingFinding(ctx context.Context, sql string) (int, bool,
	error) {
	var id int
	var local string
	err := t.inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT id,recommended_sql FROM sage.findings
		WHERE status = 'open' AND acted_on_at IS NULL AND resolved_at IS NULL
		  AND lower(regexp_replace(rtrim(btrim(recommended_sql), ';'), '\s+', ' ', 'g'))
		      = $1
		ORDER BY id DESC LIMIT 1`, normalizeSQL(sql)).Scan(&id, &local)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("find matching recommendation on %s: %w", t.inst.Name, err)
	}
	if !recommendation.SameStatement(sql, local) {
		return 0, false, nil
	}
	return id, true, nil
}

func normalizeSQL(sql string) string {
	fields := strings.Fields(strings.TrimSuffix(strings.TrimSpace(sql), ";"))
	return strings.ToLower(strings.Join(fields, " "))
}

// Execute runs the statement as the operator's approval of the finding.
func (t fleetCanaryTarget) Execute(ctx context.Context, findingID int, sql,
	rollbackSQL string, approvedBy *int) (int64, error) {
	if t.inst.Executor == nil {
		return 0, fmt.Errorf("database %s has no executor", t.inst.Name)
	}
	var local, inverse string
	err := t.inst.Pool.QueryRow(ctx, `SELECT recommended_sql,COALESCE(rollback_sql,'')
		FROM sage.findings WHERE id=$1 AND status='open' AND acted_on_at IS NULL
		AND resolved_at IS NULL`, findingID).Scan(&local, &inverse)
	if err != nil {
		return 0, fmt.Errorf("read local rollout target: %w", err)
	}
	if !recommendation.SameStatement(sql, local) ||
		(inverse != "" && !recommendation.SameStatement(rollbackSQL, inverse)) {
		return 0, fmt.Errorf("the local change or its undo changed on %s", t.inst.Name)
	}
	if inverse != "" {
		rollbackSQL = inverse
	}
	return t.inst.Executor.ExecuteManual(ctx, findingID, local, rollbackSQL, approvedBy)
}

// Rollback runs the action's stored rollback.
func (t fleetCanaryTarget) Rollback(ctx context.Context, actionLogID int64,
	reason string) error {
	if t.inst.Executor == nil {
		return fmt.Errorf("database %s has no executor", t.inst.Name)
	}
	return t.inst.Executor.RollbackAction(ctx, actionLogID, reason)
}

// ActionResult reads an action's outcome and verification verdict.
func (t fleetCanaryTarget) ActionResult(ctx context.Context, actionLogID int64) (string,
	string, error) {
	a, err := t.SourceAction(ctx, actionLogID)
	return a.Outcome, a.Verification, err
}

// ActionEffect reads the action's own v2 verdict (lab-03b).
func (t fleetCanaryTarget) ActionEffect(ctx context.Context, actionLogID int64) (
	rollout.MemberEffect, error) {
	return rollout.NewPoolEffects(t.inst.Pool).ActionEffect(ctx, actionLogID)
}

// QueryChange reads the database's change of the queries (lab-03b).
func (t fleetCanaryTarget) QueryChange(ctx context.Context, queries []string, from,
	to time.Time) (float64, bool, error) {
	return rollout.NewPoolEffects(t.inst.Pool).QueryChange(ctx, queries, from, to)
}

// RecordFleetLadder sets the action's tier-4 ladder record (lab-03b).
func (t fleetCanaryTarget) RecordFleetLadder(ctx context.Context, actionLogID int64,
	rec verify.LadderRecord) error {
	return rollout.NewPoolEffects(t.inst.Pool).RecordFleetLadder(ctx, actionLogID, rec)
}

// MonitorDeadline is when the database's own monitor of the action ends.
func (t fleetCanaryTarget) MonitorDeadline(ctx context.Context, actionLogID int64) (
	time.Time, error) {
	if t.inst.Executor == nil {
		return time.Time{}, fmt.Errorf("database %s has no executor", t.inst.Name)
	}
	return t.inst.Executor.MonitorDeadline(ctx, actionLogID)
}

// autonomyMCPBackend serves the MCP autonomy tools from the registry; a
// review also needs the database's investigations (the fleet).
type autonomyMCPBackend struct {
	registry *earned.Registry
	manager  *fleet.DatabaseManager
}

func (b autonomyMCPBackend) entry(database string) (earned.RegistryEntry, string, error) {
	if database == "" {
		dbs := b.registry.Databases()
		if len(dbs) != 1 {
			return earned.RegistryEntry{}, "", fmt.Errorf("%w: database is required",
				earned.ErrInvalidRequest)
		}
		database = dbs[0]
	}
	e, ok := b.registry.Lookup(database)
	if !ok {
		return earned.RegistryEntry{}, "", fmt.Errorf("%w: unknown database %q",
			earned.ErrInvalidRequest, database)
	}
	return e, database, nil
}

// GetAutonomy returns the ledger view of a database.
func (b autonomyMCPBackend) GetAutonomy(ctx context.Context,
	req mcp.AutonomyRequest) (any, error) {
	e, name, err := b.entry(req.Database)
	if err != nil {
		return nil, err
	}
	v, err := e.Service.View(ctx)
	if err != nil {
		return nil, err
	}
	// One trust system (roadmap 1.2): the unified grid, self-initiated
	// classes included, travels with the incident view (additive).
	trust, err := e.Service.TrustView(ctx)
	if err != nil {
		return nil, err
	}
	if e.Limiter != nil {
		e.Limiter.Annotate(ctx, &v)
		e.Limiter.AnnotateTrust(ctx, &trust)
	}
	return map[string]any{"database": name, "enforced": b.registry.Enforced(), "view": v,
		"trust": trust}, nil
}

// DowngradeAutonomy lowers a pair (or a family) for an MCP principal.
func (b autonomyMCPBackend) DowngradeAutonomy(ctx context.Context,
	req mcp.AutonomyRequest, actor string) (any, error) {
	e, _, err := b.entry(req.Database)
	if err != nil {
		return nil, err
	}
	level, err := earned.ParseLevel(req.Level)
	if err != nil {
		return nil, err
	}
	states, err := e.Service.Downgrade(ctx, earned.DowngradeRequest{
		Family: earned.Family(req.Family), Class: earned.ActionClass(req.ActionClass),
		To: level, Actor: actor, Reason: req.Reason})
	if err != nil {
		return nil, err
	}
	return map[string]any{"states": states}, nil
}

// EvaluateAutonomy proposes what a database's evidence supports and
// explains every pair it did not propose (sre_evaluate_autonomy).
func (b autonomyMCPBackend) EvaluateAutonomy(ctx context.Context,
	req mcp.AutonomyRequest) (any, error) {
	e, _, err := b.entry(req.Database)
	if err != nil {
		return nil, err
	}
	return e.Service.Evaluate(ctx)
}

// ReviewInvestigation records an MCP principal's review of a finished
// investigation: the shadow review and the investigation outcome
// (sre_review_investigation). It never approves a promotion.
func (b autonomyMCPBackend) ReviewInvestigation(ctx context.Context,
	req mcp.AutonomyRequest, actor string) (any, error) {
	e, name, err := b.entry(req.Database)
	if err != nil {
		return nil, err
	}
	var inv packetreview.Investigations
	if b.manager != nil {
		if inst := b.manager.GetInstance(name); inst != nil && inst.Investigations != nil {
			inv = inst.Investigations
		}
	}
	return packetreview.Record(ctx, e.Service, inv, packetreview.Request{
		InvestigationID: req.InvestigationID, Verdict: req.Verdict, Note: req.Note,
		ActualRootCause: req.ActualRootCause, Actor: actor})
}
