package api

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/whynot"
)

// This projection deliberately omits SQL, free-form evidence and provider
// errors. A decision is historical evidence, never a current authorization.
type recordedDecision struct {
	ID                      int64
	QueueID                 int
	Reason, Verdict, Status string
	Until                   *time.Time
}

type recordedExplanation struct {
	Reason     string      `json:"reason"`
	Sentence   string      `json:"sentence"`
	QueueID    int         `json:"queue_id,omitempty"`
	DecisionID int64       `json:"decision_id,omitempty"`
	IssueID    string      `json:"finding_id,omitempty"`
	WaitUntil  *time.Time  `json:"wait_until,omitempty"`
	Fix        *whynot.Fix `json:"fix,omitempty"`
}

func explainRecorded(d recordedDecision) recordedExplanation {
	a := recordedExplanation{DecisionID: d.ID, WaitUntil: d.Until}
	switch {
	case d.Status == "scheduled":
		a.Reason, a.Sentence = "scheduled", "You approved this change for a later time."
	case d.Status == "pending" && d.Until != nil:
		a.Reason, a.Sentence, a.QueueID = "snoozed", "You asked pg_sage to wait.", d.QueueID
	case d.Status == "pending":
		a.Reason, a.Sentence, a.QueueID = "approval_required", "This change needs your approval.", d.QueueID
	case d.Status == "never":
		a.Reason, a.Sentence = "never_here", "You turned off this kind of change for this table."
	case d.Status == "not_now":
		a.Reason, a.Sentence = "not_now", "You asked pg_sage to wait before asking again."
	case d.ID == 0:
		a.Reason, a.Sentence = "not_evaluated", "There is no recorded decision for this change yet."
	default:
		a.Reason, a.Sentence, a.Fix = whynot.Recorded(d.Reason)
	}
	return a
}

const recordedDecisionSQL = `
	WITH question AS (
		SELECT q.id,q.status,q.run_after,q.snoozed_until
		FROM sage.action_queue q
		WHERE q.finding_id=$1 AND q.proposed_sql=$2 AND
			(q.status='scheduled' OR (q.status='pending' AND q.expires_at>now()))
		ORDER BY q.id DESC LIMIT 1
	), decision AS (
		SELECT d.id,d.reason,d.verdict FROM sage.decision d
		LEFT JOIN sage.action_queue q ON q.id=d.queue_id
		WHERE (q.finding_id=$1 AND q.proposed_sql=$2)
			OR (d.queue_id IS NULL AND d.created_at>=
				(SELECT created_at FROM sage.findings WHERE id=$1)
				AND d.evidence->>'proposed_sql'=$2)
		ORDER BY d.id DESC LIMIT 1
	), answer AS (
		SELECT a.answer,a.until FROM sage.change_answer a
		JOIN sage.action_queue q ON q.id=a.queue_id
		WHERE a.database_name=$3 AND q.finding_id=$1 AND q.proposed_sql=$2
		AND a.withdrawn_at IS NULL AND a.approved_at IS NULL
		AND (a.until IS NULL OR a.until>now()) ORDER BY a.id DESC LIMIT 1
	)
	SELECT COALESCE(d.id,0),COALESCE(d.reason,''),COALESCE(d.verdict,''),
		COALESCE(q.id,0),COALESCE(q.status,a.answer,''),
		CASE WHEN q.status='scheduled' THEN q.run_after
			 WHEN q.status='pending' THEN CASE WHEN q.snoozed_until>now() THEN q.snoozed_until END
			 ELSE a.until END
		FROM (SELECT 1) x LEFT JOIN decision d ON true
		LEFT JOIN question q ON true LEFT JOIN answer a ON true`

func lastRecorded(ctx context.Context, sel namedPool, rows []map[string]any) *recordedExplanation {
	if len(rows) == 0 || sel.pool == nil {
		return nil
	}
	row := rows[0]
	id := stringValue(row["id"])
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	sql := stringValue(row["recommended_sql"])
	if strings.TrimSpace(sql) == "" {
		return &recordedExplanation{Reason: "information_only", IssueID: id,
			Sentence: "This issue is for information. There is no change to run."}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d recordedDecision
	err = sel.pool.QueryRow(ctx, recordedDecisionSQL, n, sql, sel.name).
		Scan(&d.ID, &d.Reason, &d.Verdict, &d.QueueID, &d.Status, &d.Until)
	if err != nil {
		slog.Warn("could not read the latest change decision", "finding_id", n)
		return &recordedExplanation{Reason: "decision_unavailable", IssueID: id,
			Sentence: "The latest decision could not be read. Refresh before acting."}
	}
	out := explainRecorded(d)
	out.IssueID = id
	if d.ID > 0 && d.Status == "" {
		out.Reason, out.Sentence, out.Fix = whynot.Recorded(d.Reason, sel.name)
	}
	return &out
}
