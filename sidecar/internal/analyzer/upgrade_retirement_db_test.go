package analyzer

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Replay two target-specific U4 observations through the actual analyzer,
// database and recording dispatcher. Monitor coverage is checked separately
// against live PostgreSQL because upgradecheck itself imports analyzer.
type observedUpgradeDetector struct {
	reportingDetector
	observed map[string][]string
}

const upgradeCategory = "upgrade_readiness"

func (d *observedUpgradeDetector) DetectObserved(context.Context) (
	[]Finding, map[string][]string, error) {
	return d.findings, d.observed, d.err
}

func (d *observedUpgradeDetector) target(major int, blocked bool) string {
	d.evaluated = []string{upgradeCategory}
	var ids []string
	for i := 1; i <= 7; i++ {
		ids = append(ids, fmt.Sprintf("PostgreSQL 14 to %d via pg_upgrade: U%d", major, i))
	}
	d.observed = map[string][]string{upgradeCategory: ids}
	d.findings = nil
	if blocked {
		d.findings = []Finding{{Category: upgradeCategory, ObjectType: "server",
			ObjectIdentifier: ids[3], Severity: "warning",
			Title: fmt.Sprintf("Upgrade to PostgreSQL %d: Data checksums (block)", major),
			Detail: map[string]any{"check": "U4", "source_major": 14, "target_major": major,
				"status": "block", "method": "pg_upgrade", "reason": "Checksums differ."}}}
	}
	return ids[3]
}

func TestUpgradeDetectorTargetRetirement(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "targetshift"))
	if err != nil {
		t.Fatal("could not open isolated upgrade fixture")
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	d, alerts := &observedUpgradeDetector{}, &alertingDispatcher{}
	a := New(pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	a.WithDatabaseName("orders")
	a.WithSupplementalDetector(d)
	a.WithDispatcher(alerts)
	run := func() {
		a.eval = newCycleEval()
		out := a.runSupplementalDetectors(ctx)
		if err := a.finalizeCycle(ctx, out, a.eval.resolvable(out)); err != nil {
			t.Fatalf("analyzer cycle: %v", err)
		}
	}
	old := d.target(18, true)
	run()
	current := d.target(19, true)
	run()
	run()
	checkTargetRetirement(t, pool, alerts, old, current)
	// A skipped detector must not clear the new blocker.
	d.observed, d.findings, d.evaluated = nil, nil, nil
	run()
	if alerts.count() != 3 || countFindingRows(t, pool, upgradeCategory, current, "open") != 1 {
		t.Fatal("skipped check closed an open blocker")
	}
	d.target(19, false)
	run()
	run()
	if alerts.count() != 4 || !alerts.events[3].Resolve ||
		alerts.events[3].DedupKey != alerts.events[1].DedupKey ||
		!strings.HasPrefix(alerts.events[3].Subject, "Resolved") ||
		countFindingRows(t, pool, upgradeCategory, current, "resolved") != 1 {
		t.Errorf("same target did not resolve exactly once: %+v", alerts.events)
	}
}

func checkTargetRetirement(t *testing.T, pool *pgxpool.Pool, alerts *alertingDispatcher,
	old, current string) {
	t.Helper()
	if alerts.count() != 3 || alerts.events[0].Resolve || alerts.events[1].Resolve ||
		alerts.events[0].DedupKey == alerts.events[1].DedupKey ||
		countFindingRows(t, pool, upgradeCategory, current, "open") != 1 {
		t.Fatalf("two distinct blockers and one closure required: %+v", alerts.events)
	}
	var reason string
	err := pool.QueryRow(t.Context(), `SELECT coalesce(detail->>'resolution','')
       FROM sage.findings WHERE category=$1 AND object_identifier=$2
         AND status='resolved' AND resolved_at IS NOT NULL`, upgradeCategory, old).Scan(&reason)
	if err != nil || reason != "identity_retired" {
		t.Errorf("old target needs neutral retirement: reason=%q err=%v", reason, err)
	}
	e := alerts.events[2]
	if e.Type != "finding_resolved" || !e.Resolve || e.DedupKey != alerts.events[0].DedupKey ||
		!strings.HasPrefix(e.Subject, "Retired") ||
		!strings.Contains(e.Body, "Recovery remains unverified.") ||
		strings.Contains(e.Body, "no longer detected") || e.Data["resolution"] != "identity_retired" {
		t.Errorf("a target change is not recovery: %+v", e)
	}
}
