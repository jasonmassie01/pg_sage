package cases

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/rolework"
)

func prepareQueryRewriteCandidate(h SourceQueryHint) ActionCandidate {
	expires := queryHintEvidenceTime(h).Add(7 * 24 * time.Hour)
	candidate := ActionCandidate{
		ActionType:       "prepare_query_rewrite",
		RiskTier:         "moderate",
		Confidence:       queryRewriteConfidence(h),
		ExpiresAt:        &expires,
		OutputModes:      []string{"generate_pr_or_script"},
		RollbackClass:    "application_rollback",
		VerificationPlan: queryRewriteVerificationPlan(),
		ScriptOutput:     queryRewriteScriptOutput(h),
	}
	return candidate
}

func retireQueryHintCandidate(h SourceQueryHint) ActionCandidate {
	expires := queryHintEvidenceTime(h).Add(24 * time.Hour)
	return ActionCandidate{
		ActionType:     "retire_query_hint",
		RiskTier:       "safe",
		Confidence:     0.80,
		ExpiresAt:      &expires,
		OutputModes:    []string{"execute", "script"},
		RollbackClass:  "unknown",
		RecoveryDetail: "The previous hint state has not been captured. Review the action audit and prepare the exact restoration before retiring this hint.",
		VerificationPlan: []string{
			"verify hint no longer appears in active hints",
			"rerun query without forced planner directive",
		},
		ScriptOutput: &ScriptOutput{
			Filename:     fmt.Sprintf("retire_query_hint_%d.sql", h.QueryID),
			MigrationSQL: retireQueryHintSQL(h),
			VerificationSQL: []string{
				fmt.Sprintf(
					"SELECT status FROM sage.query_hints WHERE queryid = %d;",
					h.QueryID,
				),
			},
			PRTitle: "Retire broken query hint",
			PRBody: "Generated from pg_sage query hint case. " +
				"The hint regressed during verification.",
			RiskLabels: []string{"safe", "unknown", "query_hint"},
			Format:     "sql",
		},
	}
}

// Older findings may still carry role-wide SET and RESET statements.
// Pass neither through to the approval queue or a generated script.
func roleWorkMemCandidate(f SourceFinding) ActionCandidate {
	if a, ok := dailyRoleMemory(f); ok {
		return a
	}
	expires := evidenceTime(f).Add(7 * 24 * time.Hour)
	return ActionCandidate{
		ActionType: "promote_role_work_mem", RiskTier: "moderate", Confidence: 0.76,
		ExpiresAt: &expires, OutputModes: []string{"generate_pr_or_script"},
		RollbackClass:  "unknown",
		RecoveryDetail: "Record the prior role and database settings before testing a new value.",
		ScriptOutput: &ScriptOutput{
			Filename: "review_role_memory.sql",
			MigrationSQL: "-- Review per-query hints, peak concurrency and temporary file use.\n" +
				"-- Record the current role and database defaults.\n" +
				"-- Test one session and compare memory use under load.\n",
			PRTitle: "Review role memory use", RiskLabels: []string{"moderate", "unknown"}, Format: "sql",
		},
	}
}

func dailyRoleMemory(f SourceFinding) (ActionCandidate, bool) {
	role, _ := f.Detail["role_name"].(string)
	database, _ := f.Detail["database"].(string)
	mb, err := strconv.Atoi(fmt.Sprint(f.Detail["max_mb"]))
	if err != nil || mb <= 0 || mb >= 1<<21 || role == "" || database == "" ||
		f.Category != "work_mem_promotion" || f.Detail["evidence_source"] != "daily_role_spills" ||
		role != f.ObjectIdentifier || f.RollbackSQL == "" {
		return ActionCandidate{}, false
	}
	p := rolework.Proposal{Sample: rolework.Sample{Database: database, Role: role}, MB: mb}
	if p.Statement() != f.RecommendedSQL {
		return ActionCandidate{}, false
	}
	expires := evidenceTime(f).Add(24 * time.Hour)
	return ActionCandidate{ActionType: "promote_role_work_mem", RiskTier: "moderate",
		Confidence: 0.76, ExpiresAt: &expires, OutputModes: []string{"queue_for_approval"},
		RollbackClass: "reversible", ProposedSQL: f.RecommendedSQL,
		VerificationPlan: []string{"Check the saved value for this role and database.",
			"Compare temporary bytes per call after 24 hours and again at 48 hours if needed."}}, true
}

func createStatisticsCandidate(f SourceFinding) ActionCandidate {
	expires := evidenceTime(f).Add(7 * 24 * time.Hour)
	candidate := ActionCandidate{
		ActionType:       "create_statistics",
		RiskTier:         "moderate",
		Confidence:       0.74,
		ProposedSQL:      strings.TrimSpace(f.RecommendedSQL),
		ExpiresAt:        &expires,
		OutputModes:      []string{"queue_for_approval", "generate_pr_or_script"},
		RollbackClass:    "reversible",
		VerificationPlan: verificationPlanForAction("create_statistics"),
	}
	candidate.ScriptOutput = scriptOutputFromFinding(f, candidate)
	return candidate
}

func parameterizedQueryCandidate(f SourceFinding) ActionCandidate {
	expires := evidenceTime(f).Add(7 * 24 * time.Hour)
	candidate := ActionCandidate{
		ActionType:       "prepare_parameterized_query",
		RiskTier:         "moderate",
		Confidence:       0.68,
		ExpiresAt:        &expires,
		OutputModes:      []string{"generate_pr_or_script"},
		RollbackClass:    "application_rollback",
		VerificationPlan: verificationPlanForAction("prepare_parameterized_query"),
		ScriptOutput:     parameterizedQueryScriptOutput(f),
	}
	return candidate
}

func applyQueryHintCandidate(f SourceFinding) ActionCandidate {
	expires := evidenceTime(f).Add(24 * time.Hour)
	queryID := detailQueryID(f)
	candidate := ActionCandidate{
		ActionType:    "apply_query_hint",
		RiskTier:      "moderate",
		Confidence:    0.70,
		ProposedSQL:   strings.TrimSpace(f.RecommendedSQL),
		ExpiresAt:     &expires,
		OutputModes:   []string{"queue_for_approval", "generate_pr_or_script"},
		RollbackClass: "reversible",
		VerificationPlan: []string{
			"verify hint row exists in hint_plan.hints",
			"review the hinted vs unhinted EXPLAIN in detail.hint_evidence",
			"monitor query latency and error rate after deployment",
		},
		BlockedReason: "planner hints require approval and revalidation",
		ScriptOutput: &ScriptOutput{
			Filename:     "apply_query_hint_" + queryID + ".sql",
			MigrationSQL: strings.TrimSpace(f.RecommendedSQL),
			RollbackSQL:  strings.TrimSpace(f.RollbackSQL),
			VerificationSQL: []string{
				"SELECT query_id FROM hint_plan.hints WHERE query_id = " +
					queryID + ";",
				"-- Rerun EXPLAIN for the affected query with pg_hint_plan enabled.",
			},
			PRTitle: "Review query hint for query " + queryID,
			PRBody: "Generated from pg_sage query tuner case " + f.ID +
				". Apply only after plan review and rollback readiness.",
			RiskLabels: []string{"moderate", "reversible", "query_tuning"},
			Format:     "sql",
		},
	}
	if queryID == "" {
		candidate.ScriptOutput = nil
	}
	return candidate
}

func investigateQueryCandidate(f SourceFinding) ActionCandidate {
	expires := evidenceTime(f).Add(24 * time.Hour)
	query := detailString(f.Detail, "query", "")
	queryID := detailQueryID(f)
	candidate := ActionCandidate{
		ActionType:    "investigate_query_plan",
		RiskTier:      "safe",
		Confidence:    0.65,
		ExpiresAt:     &expires,
		OutputModes:   []string{"generate_pr_or_script"},
		RollbackClass: "not_applicable",
		VerificationPlan: []string{
			"capture EXPLAIN plan for the query",
			"identify missing index, stale stats, memory spill, or query rewrite path",
			"rerun pg_sage after remediation to confirm the case clears",
		},
		ScriptOutput: queryInvestigationScriptOutput(f, query, queryID),
	}
	return candidate
}

func queryRewriteConfidence(h SourceQueryHint) float64 {
	if h.BeforeCost != nil && h.AfterCost != nil && *h.BeforeCost > *h.AfterCost {
		return 0.78
	}
	return 0.65
}

func queryRewriteScriptOutput(h SourceQueryHint) *ScriptOutput {
	queryID := fmt.Sprintf("%d", h.QueryID)
	return &ScriptOutput{
		Filename:     "query_rewrite_" + queryID + ".sql",
		MigrationSQL: queryRewriteBody(h),
		RollbackSQL:  "-- Revert the application query change from version control.",
		VerificationSQL: []string{
			"-- Run EXPLAIN (ANALYZE, BUFFERS) for old and rewritten query.",
			"-- Compare latency, row estimates, temp IO, and plan stability.",
		},
		PRTitle: "Review query rewrite for query " + queryID,
		PRBody: "Generated from pg_sage query tuning case. " +
			"Review the application query rewrite before deployment.",
		RiskLabels: []string{"moderate", "application_rollback", "query_rewrite"},
		Format:     "sql",
	}
}

func queryRewriteBody(h SourceQueryHint) string {
	var b strings.Builder
	b.WriteString("-- Query rewrite candidate generated by pg_sage\n")
	if h.HintText != "" {
		b.WriteString("-- Existing hint: ")
		b.WriteString(h.HintText)
		b.WriteString("\n")
	}
	if h.RewriteRationale != "" {
		b.WriteString("-- Rationale: ")
		b.WriteString(strings.ReplaceAll(h.RewriteRationale, "\n", " "))
		b.WriteString("\n")
	}
	b.WriteString(strings.TrimSpace(h.SuggestedRewrite))
	b.WriteString("\n")
	return b.String()
}

func retireQueryHintSQL(h SourceQueryHint) string {
	return fmt.Sprintf(
		"UPDATE sage.query_hints SET status = 'retired' "+
			"WHERE queryid = %d AND hint_text = %s;",
		h.QueryID,
		sqlLiteral(h.HintText),
	)
}

// parameterizedQueryScriptOutput names the statement shape the tuner wrote
// in detail.normalized_query (tuning-11; its object identifier is only a
// hash), else the object identifier. Every line of it stays commented.
func parameterizedQueryScriptOutput(f SourceFinding) *ScriptOutput {
	query := detailString(f.Detail, "normalized_query", f.ObjectIdentifier)
	return &ScriptOutput{
		Filename: "parameterize_query_" + sanitizeScriptPart(f.ID) + ".sql",
		MigrationSQL: "-- Application query parameterization plan generated by pg_sage\n" +
			"-- Normalized query shape:\n" + sqlLineComment(query) + "\n",
		RollbackSQL: "-- Revert the application query change from version control.",
		VerificationSQL: []string{
			"-- Compare pg_stat_statements entries before and after deployment.",
			"-- Confirm queryid churn decreases and latency remains stable.",
		},
		PRTitle: "Review parameterized query change",
		PRBody: "Generated from pg_sage query tuning case " + f.ID +
			". Verify semantics and plan stability before deployment.",
		RiskLabels: []string{"moderate", "application_rollback", "query_tuning"},
		Format:     "sql",
	}
}

// sqlLineComment comments out every line of text. PostgreSQL and psql end a
// "--" comment at \r as well as \n, so a bare \r in workload query text
// (pg_stat_statements keeps a statement's own comments) must not end the
// comment and leave the rest of the text executable in the script.
func sqlLineComment(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return "-- " + strings.ReplaceAll(text, "\n", "\n-- ")
}

func queryInvestigationScriptOutput(
	f SourceFinding,
	query string,
	queryID string,
) *ScriptOutput {
	if queryID == "" {
		return nil
	}
	if query == "" {
		query = "-- Query text was not captured; use pg_stat_statements queryid " +
			queryID + " to locate it."
	}
	return &ScriptOutput{
		Filename: "investigate_query_" + queryID + ".sql",
		MigrationSQL: "-- Read-only query investigation generated by pg_sage\n" +
			"EXPLAIN (ANALYZE, BUFFERS, VERBOSE)\n" +
			strings.TrimSpace(query) + ";\n",
		RollbackSQL: "-- No rollback required for read-only investigation.",
		VerificationSQL: []string{
			"-- Attach EXPLAIN output to the case.",
			"-- Confirm follow-up action is index, stats, memory, or query rewrite.",
		},
		PRTitle: "Investigate query plan for query " + queryID,
		PRBody: "Generated from pg_sage case " + f.ID +
			". This is a read-only investigation artifact.",
		RiskLabels: []string{"safe", "not_applicable", "query_investigation"},
		Format:     "sql",
	}
}

func detailQueryID(f SourceFinding) string {
	var identity int64
	identityKnown := false
	if strings.HasPrefix(f.ObjectIdentifier, "queryid:") {
		text := strings.TrimPrefix(f.ObjectIdentifier, "queryid:")
		var err error
		identity, err = strconv.ParseInt(text, 10, 64)
		identityKnown = err == nil && strconv.FormatInt(identity, 10) == text
		if !identityKnown {
			return ""
		}
	}
	value, exists := f.Detail["queryid"]
	if !exists {
		if identityKnown {
			return strconv.FormatInt(identity, 10)
		}
		return ""
	}
	// A rounded legacy float can only be recovered from a compatible exact
	// identity. Never turn its rounded decimal expansion into an identifier.
	if n, ok := value.(float64); ok && math.Abs(n) > 9007199254740991 {
		if identityKnown && n == float64(identity) {
			return strconv.FormatInt(identity, 10)
		}
		return ""
	}
	id, ok := exactDetailQueryID(value)
	if !ok || (identityKnown && id != identity) {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func exactDetailQueryID(value any) (int64, bool) {
	var text string
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || math.Abs(v) > 9007199254740991 {
			return 0, false
		}
		return int64(v), true
	case json.Number:
		text = v.String()
	case string:
		text = strings.TrimSpace(v)
	default:
		return 0, false
	}
	id, err := strconv.ParseInt(text, 10, 64)
	return id, err == nil
}

func queryRewriteVerificationPlan() []string {
	return []string{
		"compare old and rewritten EXPLAIN plans in CI or staging",
		"verify row counts and semantics match",
		"monitor latency, temp IO, and error rate after deployment",
	}
}

func sqlLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
