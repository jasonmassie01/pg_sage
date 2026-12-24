package changeplan

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/pgconf"
)

// Checks are live, single-statement assertions under the store timeout.
// No explicit equality means "the named setting is present and effective".
func (e *Engine) check(ctx context.Context, tx pgx.Tx, p Plan, s Step) error {
	if err := verifyOn(ctx, tx, p.ID); err != nil {
		if errors.Is(err, ErrHashMismatch) || errors.Is(err, ErrNotApproved) {
			return e.void(ctx, tx, p, err)
		}
		return err
	}
	now := e.cfg.Now()
	ok, why, err := readCheck(ctx, tx, s)
	if err != nil {
		return fmt.Errorf("plan %d check step %d: %w", p.ID, s.Ordinal, err)
	}
	state := StateFailed
	if ok {
		state = StateKept
	}
	return e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StatePending, state, stepWrite{
		reason: why, detail: map[string]any{"setting": s.Setting, "observed_at": now, "passed": ok}})
}

// Keep a failed probe from aborting the transaction that must record its
// failure. A broken connection or cancelled transaction still stops the tick.
func readCheck(ctx context.Context, tx pgx.Tx, s Step) (bool, string, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return false, "", err
	}
	ok, why, err := checkSetting(ctx, probe, s)
	if err != nil {
		if rollback := probe.Rollback(ctx); rollback != nil {
			return false, "", errors.Join(err, rollback)
		}
		return false, fmt.Sprintf("inconclusive: cannot read %s: %v", s.Setting, err), nil
	}
	return ok, why, probe.Commit(ctx)
}

func supportedCheck(s Step) bool {
	return s.Metric == MetricReadback && pgconf.AdvisorGUC(s.Setting) &&
		s.Setting != "statement_timeout" && s.Setting != "lock_timeout" &&
		(s.Landing == nil || s.Landing.Setting == s.Setting)
}

func checkSetting(ctx context.Context, tx pgx.Tx, s Step) (bool, string, error) {
	if !supportedCheck(s) {
		return false, "unsupported setting check", nil
	}
	var raw, display string
	var pending bool
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT setting,current_setting(name),pending_restart
  FROM pg_catalog.pg_settings WHERE name=$1`, s.Setting).Scan(&raw, &display, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "inconclusive: setting unavailable: " + s.Setting, nil
	}
	if err != nil {
		return false, "", err
	}
	if s.Landing != nil {
		ok, why := landingRead(*s.Landing, raw, display, pending)
		return ok, why, nil
	}
	return !pending, fmt.Sprintf("%s is %s (pending restart: %t)", s.Setting, display, pending), nil
}
