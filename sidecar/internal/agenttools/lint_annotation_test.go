package agenttools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/migration"
)

// Static review runs the actual reader. The projection has no error or validation
// path and keeps no state between calls. Exercise mixed items in a single response.
func TestLintResultOfRefreshLocks(t *testing.T) {
	t.Parallel()
	const sql = "REFRESH MATERIALIZED VIEW app.daily; " +
		"REFRESH MATERIALIZED VIEW CONCURRENTLY app.mv;"
	for major := 14; major <= 19; major++ {
		opts := migration.ReviewOptions{PGVersion: major, Static: true}
		rep, err := migration.Review(context.Background(), nil, sql, opts)
		if err != nil {
			t.Fatalf("PG%d static refresh review: %v", major, err)
		}
		data, err := json.Marshal(lintResultOf(rep))
		if err != nil {
			t.Fatalf("PG%d marshal lint response: %v", major, err)
		}
		checkRefreshLocks(t, major, data)
	}
}

func checkRefreshLocks(t *testing.T, major int, data []byte) {
	t.Helper()
	var wire struct {
		Statements []struct {
			RuleID         string          `json:"rule_id"`
			Table          string          `json:"table"`
			StatementIndex int             `json:"statement_index"`
			Annotation     bool            `json:"annotation"`
			RiskScore      float64         `json:"risk_score"`
			LockLevel      json.RawMessage `json:"lock_level"`
		} `json:"statements"`
		Review migration.Report `json:"review"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("PG%d decode lint response: %v", major, err)
	}
	if len(wire.Statements) != 3 || len(wire.Review.Statements) != 2 {
		t.Fatalf("PG%d expected two refreshes and three flat items: %s", major, data)
	}
	block, timeout, refresh := wire.Statements[0], wire.Statements[1], wire.Statements[2]
	if block.Annotation || string(block.LockLevel) != `"ACCESS EXCLUSIVE"` ||
		!timeout.Annotation || timeout.RuleID != "ddl_missing_lock_timeout" ||
		timeout.LockLevel != nil || timeout.RiskScore != 0 {
		t.Errorf("PG%d blocking refresh and timeout warning mixed up: %s", major, data)
	}
	nested := wire.Review.Statements[1].Annotations
	if len(nested) != 1 || nested[0].LockLevel != "EXCLUSIVE" ||
		nested[0].RuleID != "ddl_refresh_concurrent" || nested[0].Table != "app.mv" {
		t.Fatalf("PG%d unexpected nested refresh: %+v", major, nested)
	}
	if !refresh.Annotation || refresh.StatementIndex != 2 || refresh.RiskScore != 0 ||
		refresh.RuleID != nested[0].RuleID || refresh.Table != nested[0].Table ||
		string(refresh.LockLevel) != `"EXCLUSIVE"` {
		t.Errorf("PG%d flat refresh lock_level=%s, want EXCLUSIVE for app.mv: %s",
			major, refresh.LockLevel, data)
	}
}

// A new rule must carry its own level without a second catalog of rules in agenttools.
func TestLintResultOfAnnotationLocks(t *testing.T) {
	t.Parallel()
	rep := migration.Report{Statements: []migration.StatementReview{{
		Index: 1, Annotations: []migration.Annotation{
			{RuleID: "other_advice", LockLevel: "SHARE"},
			{RuleID: "no_lock"},
		},
	}}}
	got := lintResultOf(rep).Statements
	if len(got) != 2 || got[0].LockLevel != "SHARE" || got[1].LockLevel != "" {
		t.Fatalf("expected each annotation's own lock level, got %+v", got)
	}
}
