package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

func TestPilotEstimateIDs(t *testing.T) {
	for _, id := range []int64{-9223372036854775807, 9223372036854775807} {
		for _, format := range []string{
			`{"queryids":[%d],"estimated_improvement_pct":12.5}`,
			`{"queryid":%d,"estimated_improvement_pct":12.5}`,
			`{"predicted_effect":{"method":"model","metric":"mean_exec_time",
                "target_queryids":[%d],"expected_change_pct":-12.5}}`,
		} {
			d := detailMap(json.RawMessage(fmt.Sprintf(format, id)))
			p := predictionFromDetail(verify.ClassIndexCreate, d)
			if len(p.TargetQueryIDs) != 1 || p.TargetQueryIDs[0] != id ||
				!p.Predicts() || *p.ExpectedChangePct != -12.5 {
				t.Errorf("lost %d in %+v", id, p)
			}
		}
	}
	for _, raw := range []string{"", "[]", "{}{}", "null", "{"} {
		if parsed := detailMap(json.RawMessage(raw)); parsed != nil {
			t.Errorf("accepted malformed detail %q: %+v", raw, parsed)
		}
	}
	for _, invalid := range []string{"1.5", "0", "9223372036854775808"} {
		d := detailMap(json.RawMessage(`{"queryids":[` + invalid +
			`],"estimated_improvement_pct":12.5}`))
		if p := predictionFromDetail(verify.ClassIndexCreate, d); len(p.TargetQueryIDs) > 0 {
			t.Errorf("malformed target %q became %v", invalid, p.TargetQueryIDs)
		}
	}
}

const pilotID int64 = -9111354114377665479

func pilotMonitor(t *testing.T, marker int64) monitorPlan {
	t.Helper()
	encoded := fmt.Sprintf(`{"review_target_queryid":%d,"target_queryids":[%d],
 "predicted_effect":{"method":"none","metric":"mean_exec_time","target_queryids":[%d]},
 "verify_baseline":{"%d":{"calls":120,"buckets":30,"mean_ns":10000000}}}`,
		marker, pilotID, pilotID, pilotID)
	var state monitorState
	if err := json.Unmarshal([]byte(encoded), &state); err != nil {
		t.Fatal(err)
	}
	p := monitorPlan{class: verify.ClassIndexCreate, executedAt: time.Now().Add(-time.Hour)}
	p.applyState(state, effectIndexSQL)
	return p
}

func TestPilotMonitorSafety(t *testing.T) {
	for _, tc := range []struct {
		name             string
		target           int64
		calls, latencyMS int
		want             string
	}{
		{"better", pilotID, 120, 4, verify.OutcomeNeutral},
		{"same", pilotID, 30, 10, verify.OutcomeNeutral},
		{"worse", pilotID, 120, 25, verify.OutcomeRegressed},
		{"too few", pilotID, 29, 4, verify.OutcomeInsufficient},
		{"unavailable", pilotID, 0, 0, verify.OutcomeInsufficient},
		{"no marker", 0, 120, 4, verify.OutcomeUnverifiable},
		{"wrong marker", pilotID + 1, 120, 4, verify.OutcomeUnverifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := pilotMonitor(t, tc.target)
			cfg := RollbackMonitorConfig{observe: func(_ context.Context, ids []int64,
				from, _ time.Time) (map[int64]verify.Measurement, error) {
				if len(ids) != 1 || ids[0] != pilotID || !from.Equal(p.executedAt) {
					t.Fatalf("unexpected read %v from %v", ids, from)
				}
				if tc.calls == 0 {
					return nil, errors.New("history read failed")
				}
				return map[int64]verify.Measurement{pilotID: {Samples: tc.calls,
					AverageLatency: time.Duration(tc.latencyMS) * time.Millisecond, Buckets: 30}}, nil
			}}
			o := p.judge(t.Context(), nil, cfg, time.Now()).outcome
			if o.Verdict != tc.want || o.Reason == "" || o.Predicted.Predicts() {
				t.Fatalf("want %s without a forecast, got %+v", tc.want, o)
			}
			if tc.calls == 0 && !strings.Contains(o.Reason, "history read failed") {
				t.Errorf("lost error in %q", o.Reason)
			}
			if o.Verdict == verify.OutcomeNeutral &&
				(!strings.Contains(o.Reason, "not credited") || o.Evidence["comparison"] == nil) {
				t.Errorf("unexplained neutral result: %+v", o)
			}
		})
	}
}
