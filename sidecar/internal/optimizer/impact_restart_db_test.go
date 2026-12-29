package optimizer

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/snapstore"
)

// The collector reads the WAL position after table pages on a primary.
// Two known adjoining database epochs bracket the older reading. Store
// actual catalog identities and counters through the existing history writer.
func storeDayOpening(t *testing.T, pool *pgxpool.Pool, s *collector.Snapshot, end time.Time) {
	t.Helper()
	s.System.RelationStatsEpoch = end.Add(-72 * time.Hour)
	writer := snapstore.NewWriter()
	for _, offset := range []time.Duration{-time.Minute, 0} {
		s.System.WALReadAt = end.Add(-26*time.Hour + offset)
		at := s.System.WALReadAt.Add(-time.Second)
		// Publish the same current-format evidence as a live collector.
		// TestImpactIntervalLegacyOpening removes it for the legacy control.
		s.CollectedAt = at
		s.ObserveRelations(nil)
		payload := map[string]any{"system": s.System}
		if offset == 0 {
			payload["tables"] = s.Tables
			payload["indexes"] = s.Indexes
			payload["partitions"] = []collector.PartitionInfo{}
			payload["partitioned_indexes"] = []collector.PartitionedIndex{}
		}
		var rows []snapstore.Row
		for name, data := range payload {
			doc, err := json.Marshal(data)
			if err != nil {
				t.Fatalf("marshal %s: %v", name, err)
			}
			rows = append(rows, snapstore.Row{Category: name, Data: doc})
		}
		if err := writer.Persist(t.Context(), pool, at, rows); err != nil {
			t.Fatalf("store baseline at %s: %v", at, err)
		}
	}
}

func storeDecisionOpening(t *testing.T, pool *pgxpool.Pool, end time.Time) uint32 {
	t.Helper()
	s := fixtureCounters(t, pool, "public", "orders")
	storeDayOpening(t, pool, s, end)
	return s.Tables[0].RelID
}

// Simulate a restart after 5,000 real new inserts. Only the last hour,
// modelled with reads, is in the live observer. Price the recorded writes
// over the same 24 credited hours, then change only the older table OID.
func TestImpactIntervalStoredOpening(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	oid := storeDecisionOpening(t, pool, end)
	changeDecisionRows(t, pool, 5000, `INSERT INTO public.orders(customer_id,status,total)
		SELECT g, 'open', g FROM generate_series(1,5000) g`)
	s := decisionSnapshot(t, pool, end, time.Hour, 0, false)
	if s.Tables[0].RelID != oid || s.Tables[0].NTupIns != 55000 {
		t.Fatalf("need the same object and all provisioning writes: %+v", s.Tables[0])
	}
	good := decisionAdmission(t, pool, s)
	w := good.Rec.Worth
	if good.Outcome != AdmitAccepted || !good.Rec.Validated || w == nil ||
		w.HoursSeen != 24 || math.Abs(w.WriteMsPerDay-250) > 1e-7 {
		t.Errorf("compatible earlier counters must price all 5,000 inserts: %+v, %+v", good, w)
	}
	changeDecisionRows(t, pool, 1, `UPDATE sage.snapshots
		SET data=jsonb_set(data,'{0,relid}',to_jsonb($1::bigint)) WHERE category='tables'`,
		int64(oid)+1)
	bad := decisionAdmission(t, pool, s)
	r := bad.Rec
	if r.Validated || r.WhatIf == WhatIfVerified || r.Worth == nil ||
		r.Worth.WriteMsPerDay >= 0 || r.WhatIfReason == "" {
		t.Fatalf("same name with a different OID supplied write evidence: %+v, %+v", bad, r.Worth)
	}
}
