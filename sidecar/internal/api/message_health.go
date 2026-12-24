package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

type messageHealth struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

type messageQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Only the latest delivery outcome is needed. Never load the channel
// configuration, subject, message or provider error into Home.
const messageHealthSQL = `/* pg_sage */ WITH available AS (
 SELECT c.databases,CASE WHEN l.status IN ('error','failed')
    AND (c.test_passed_at IS NULL OR l.sent_at>=c.test_passed_at) THEN 'delivery_failed'
   WHEN c.test_passed_at IS NULL AND l.status IS DISTINCT FROM 'sent' THEN 'untested'
   ELSE '' END AS state
 FROM sage.notification_channels c LEFT JOIN LATERAL (
   SELECT status,sent_at FROM sage.notification_log
   WHERE channel_id=c.id AND sent_at IS NOT NULL AND status IN ('sent','error','failed')
   ORDER BY sent_at DESC,id DESC LIMIT 1
 ) l ON true
 WHERE c.enabled AND EXISTS (SELECT FROM sage.notification_rules r
  WHERE r.channel_id=c.id AND r.enabled AND
    (r.delivery_class='page' OR r.event IN ('finding_critical','incident_detected',
     'incident_escalated','class:page','*')))
), per_database AS (
 SELECT d.name,CASE
  WHEN bool_or(a.state='delivery_failed') THEN 'delivery_failed'
  WHEN count(a.state)=0 THEN 'no_route'
  WHEN bool_and(a.state='untested') THEN 'untested'
  ELSE '' END AS state
 FROM unnest($1::text[]) d(name) LEFT JOIN available a
 ON cardinality(a.databases)=0 OR d.name=ANY(a.databases)
 GROUP BY d.name
)
SELECT COALESCE((array_agg(state ORDER BY CASE state WHEN 'delivery_failed' THEN 0
  WHEN 'no_route' THEN 1 ELSE 2 END))[1],''),count(*)
 FROM per_database WHERE state<>''`

func readMessageHealth(ctx context.Context, q messageQuery, names []string) (messageHealth, error) {
	var state messageHealth
	err := q.QueryRow(ctx, messageHealthSQL, names).Scan(&state.Code, &state.Count)
	return state, err
}

func addMessageHealth(ctx context.Context, reader onboardingReader, names []string, out map[string]any) {
	f, ok := reader.(*fleetOnboardingReader)
	if !ok || !isAdmin(ctx) || f.control == nil || len(names) == 0 {
		return
	}
	q, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, err := readMessageHealth(q, f.control, names)
	if err != nil {
		slog.Warn("could not read message health", "error", err)
		state = messageHealth{Code: "unknown"}
	}
	if state.Code != "" {
		out["message_health"] = state
	}
}
