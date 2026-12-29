package alerting

import (
	"strings"
	"testing"
)

// The legacy manager polls serially. Restart it between two generations
// that would use the same external incident key. The channel is local.
func TestSignalDeliveryOlderLegacyClose(t *testing.T) {
	fx, sink := legacySubscription(t, &subscriptionFault{})
	fx.evaluate(t, 1)
	if sink.sentFor(fx.finding) != 1 {
		t.Fatalf("first incident was not delivered: %+v", sink.alerts)
	}
	_, err := fx.pool.Exec(t.Context(), `UPDATE sage.alert_log
	    SET sent_at=now()-interval '3 hours' WHERE finding_id=$1`, fx.finding)
	if err != nil {
		t.Fatal(err)
	}
	markResolved(t, fx.pool, fx.finding, "now()")
	fx.manager = New(fx.pool, ManagerConfig{}, map[string][]Channel{"critical": {sink}}, noop)
	fx.manager.lastCheck = dbNow(t, fx.pool)
	next := insertAlertFinding(t, fx.pool, "critical", "new-episode")
	tag, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings n SET
		category=f.category,object_type=f.object_type,object_identifier=f.object_identifier,
		detail=f.detail,title='New failure' FROM sage.findings f WHERE f.id=$1 AND n.id=$2`,
		fx.finding, next)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed new episode: %v %v", tag, err)
	}
	fx.evaluate(t, 2)
	opened := false
	for _, a := range sink.alerts {
		for _, f := range a.Findings {
			if opened && a.Resolved && f.ID == fx.finding {
				t.Fatal("resolved the previous generation after the new page")
			}
			opened = opened || (f.ID == next && !a.Resolved)
		}
	}
	if !opened || sink.sentFor(next) != 1 {
		t.Errorf("never delivered the new generation exactly once: %+v", sink.alerts)
	}
}

func TestSignalDeliveryLegacyRuleDisabled(t *testing.T) {
	fx, sink := legacySubscription(t, &subscriptionFault{})
	fx.evaluate(t, 1)
	_, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings
	    SET status='resolved', resolved_at=now(),
	        detail=detail || '{"resolution":"rule_disabled"}'::jsonb
	    WHERE id=$1`, fx.finding)
	if err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 2)
	n := 0
	for _, a := range sink.alerts {
		if !a.Resolved || len(a.Findings) != 1 || a.Findings[0].ID != fx.finding {
			continue
		}
		body, err := new(SlackChannel).buildPayload(a)
		if err != nil || !strings.Contains(string(body), "unverified") ||
			strings.Contains(string(body), "resolved") {
			t.Errorf("disabled rule announced recovery: %s %v", body, err)
		}
		n++
	}
	if n != 1 || sink.sentFor(fx.finding) != 1 {
		t.Errorf("expected one delivered incident and a single neutral close: %+v", sink.alerts)
	}
}
