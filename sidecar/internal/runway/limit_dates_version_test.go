package runway

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

type ageSource struct {
	erroringRunner
	version int64
}

func (s ageSource) Run(ctx context.Context, id probes.ID, a probes.Args) probes.Result {
	if id != probes.XIDRunwayProbe || s.version == 0 {
		return s.erroringRunner.Run(ctx, id, a)
	}
	return probes.Result{ProbeID: id, Status: probes.StatusOK, Rows: []probes.Row{
		{"server_version_num": s.version, "cluster_xid_age": 10.0, "cluster_mxid_age": 10.0},
	}}
}

// A full legacy counter is a warning only when the format is known to be 32-bit.
// Other probes deliberately fail. Inspect both tick status and persisted findings.
func TestLimitDatesMemberFormat(t *testing.T) {
	pool, ctx := livePool(t)
	for _, v := range []int64{190000, 0, 180004} {
		clearMXFindings(t, ctx, pool)
		m := mxMonitor(t, pool, fmt.Sprintf("dates_%d_%d", v, time.Now().UnixNano()))
		m.runner = ageSource{version: v}
		reads := 0
		m.mxRead = func(context.Context) (MXMemberEstimate, error) {
			reads++
			return MXMemberEstimate{Status: MXMeasured, Members: MXMemberSafeThreshold + 1,
				MXControl: MXControl{CheckpointAt: evalAt, NextMXID: 201, OldestMXID: 1},
				Live:      200, Sampled: 100, MeanMembers: 10737418.245}, nil
		}
		res, err := m.Tick(ctx)
		if err == nil {
			t.Fatal("errors from unreadable probes disappeared")
		}
		rows := mxFindingRows(t, ctx, pool)
		mx := res.MXMembers
		switch v {
		case 190000:
			if reads != 0 || mx != nil || len(rows) != 0 {
				t.Errorf("64-bit server used legacy member estimate: %d reads %v", reads, rows)
			}
		case 0:
			if mx == nil || !mx.Recorded || mx.Opened || mx.Resolved || len(rows) > 0 ||
				!math.IsNaN(mx.Runway.SecondsToSafe) {
				t.Errorf("unknown member format projected or discarded evidence: %+v %v", mx, rows)
			}
		default:
			if mx == nil || !mx.Recorded || !mx.Opened || len(rows) != 1 ||
				rows["open:critical"] != 1 {
				t.Errorf("legacy format lost warning: %+v %v", mx, rows)
			}
		}
	}
}
