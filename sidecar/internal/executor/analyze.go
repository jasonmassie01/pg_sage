package executor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// The concurrency semaphore is shared across the fleet. A cooldown is
// local to a registration and physical table. An in-flight reservation
// closes the race between checking the last time and collecting proof.
var (
	recentAnalyzesMu sync.Mutex
	recentAnalyzes   = map[string]time.Time{}
	activeAnalyzes   = map[string]bool{}
)

func (e *Executor) analyzeKey(a analyzeAdmission) string {
	// An unregistered executor has no member ID. A stable endpoint keeps its
	// cooldown across pool replacement and separates independent clusters
	// whose catalogs can allocate the same database and table OIDs.
	if e.databaseName == "" && e.databaseID == nil && e.pool != nil {
		c := e.pool.Config().ConnConfig
		return fmt.Sprintf("\x00%s\x00%d\x00%s\x00%d/%d",
			c.Host, c.Port, c.Database, a.Database, a.Relation)
	}
	var id int
	if e.databaseID != nil {
		id = *e.databaseID
	}
	return fmt.Sprintf("%s\x00%d/%d/%d", e.databaseName, id, a.Database, a.Relation)
}

func checkAnalyzeCooldown(key string, minutes int) bool {
	recentAnalyzesMu.Lock()
	defer recentAnalyzesMu.Unlock()
	return cooling(key, minutes)
}

func cooling(key string, minutes int) bool {
	if minutes <= 0 {
		return false
	}
	last, ok := recentAnalyzes[key]
	return activeAnalyzes[key] || (ok && time.Since(last) < time.Duration(minutes)*time.Minute)
}

func reserveAnalyze(key string, minutes int) bool {
	recentAnalyzesMu.Lock()
	defer recentAnalyzesMu.Unlock()
	if activeAnalyzes[key] || cooling(key, minutes) {
		return false
	}
	activeAnalyzes[key] = true
	return true
}

func releaseAnalyze(key string) {
	recentAnalyzesMu.Lock()
	defer recentAnalyzesMu.Unlock()
	delete(activeAnalyzes, key)
}

func markAnalyzed(key string) {
	recentAnalyzesMu.Lock()
	defer recentAnalyzesMu.Unlock()
	recentAnalyzes[key] = time.Now()
}

// Bind the executor's physical precondition to the same member and table
// the action connection proved. A stale or missing fence cannot be repaired
// by simply resolving the table's name again.
func admittedTable(before map[string]any) (analyzeAdmission, error) {
	a, ok := before["analyze_admission"].(analyzeAdmission)
	t, pinned := before["effect_target"].(effectTarget)
	if !ok || !pinned || t.Kind != "maintenance" || !t.Present || t.Object != a.Name ||
		t.DatabaseOID != a.Database || t.TableOID != a.Relation || a.Relation == 0 {
		return a, fmt.Errorf("%w: check ANALYZE database and table identity", errTargetChanged)
	}
	return a, nil
}

func (e *Executor) executeAnalyze(ctx context.Context, sql string, before map[string]any,
	d ActionPolicyDecision) error {
	a, err := admittedTable(before)
	if err != nil {
		return err
	}
	if e.analyzeSem != nil {
		select {
		case e.analyzeSem <- struct{}{}:
			defer func() { <-e.analyzeSem }()
		case <-ctx.Done():
			return fmt.Errorf("waiting for ANALYZE slot: %w", ctx.Err())
		}
	}
	cfg, _, _ := e.policySnapshot()
	if cfg == nil || analyzeRelation(sql) == "" {
		return errAnalyzeGuard
	}
	tc := cfg.Tuner
	key := e.analyzeKey(a)
	if !reserveAnalyze(key, tc.AnalyzeCooldownMinutes) {
		return fmt.Errorf("%w: this table is in cooldown", errAnalyzeGuard)
	}
	defer releaseAnalyze(key)
	timeout := time.Duration(tc.AnalyzeTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	var proof analyzeExecution
	guard := proof.guard(a, tc.AnalyzeMaxTableMB)
	lock := e.lockOption(sql, d)
	if err := ExecInTransaction(ctx, e.actionDB(), sql, timeout, lock, guard); err != nil {
		return err
	}
	proof.confirm(ctx, e.pool, a)
	before["analyze_execution"] = proof
	if proof.Verified {
		markAnalyzed(key)
	}
	return nil
}

// isAnalyzeStatement checks the leading command only. The stricter
// analyzeRelation and the SQL validator gate actual execution.
func isAnalyzeStatement(sql string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "ANALYZE")
}
