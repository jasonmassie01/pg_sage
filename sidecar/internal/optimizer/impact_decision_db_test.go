package optimizer

import (
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Real PostgreSQL catalogs and rollup tables, synthetic workload times.
// Only the relative plan cost (100 -> 40) is fixed to isolate the decision.
// TestImpactIntervalWorthWithoutStart also requires real HypoPG.
func pairedDecisionOptimizer(pool *pgxpool.Pool, id int64) *Optimizer {
	o := floorOptimizer(pool)
	o.whatIf = fakeWhatIf{available: true, result: WhatIfResult{
		Improvement: 60, Measured: 1, SizeBytes: 8192,
		costs: []readCost{{id: id, before: 100, after: 40}},
	}}
	return o
}

func decisionHour(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	s := &collector.Snapshot{}
	dayOfQueries(t, pool, s, 11)
	return s.CollectedAt.UTC().Truncate(time.Hour)
}

func changeDecisionRows(t *testing.T, pool *pgxpool.Pool, n int64, sql string, args ...any) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), sql, args...)
	if err != nil || tag.RowsAffected() != n {
		t.Fatalf("change %d fixture rows: %v, %v", n, tag, err)
	}
}

// All modeled insert and read deltas occur during the complete query hours.
// Leave real provisioning counts and the same physical identities at both
// endpoints. Include two hours for the rollup pair's opening lookback.
func decisionSnapshot(t *testing.T, pool *pgxpool.Pool, end time.Time,
	span time.Duration, writes int64, partitioned bool) *collector.Snapshot {
	t.Helper()
	rel := "orders"
	q := collector.QueryStats{QueryID: 11, Calls: 24000, TotalExecTime: 480000,
		MeanExecTime: 20, Query: "SELECT id,total FROM public.orders WHERE customer_id=$1"}
	if partitioned {
		rel = "orders_leaf"
		q.QueryID = 12
		q.Query = "SELECT id,total FROM public.orders_group WHERE customer_id=$1"
	}
	start := fixtureCounters(t, pool, "public", rel)
	if partitioned {
		parent := collector.TableStats{SchemaName: "public", RelName: "orders_group", Relkind: "p"}
		err := pool.QueryRow(t.Context(), "SELECT 'public.orders_group'::regclass::oid").
			Scan(&parent.RelID)
		if err != nil || parent.RelID == 0 {
			t.Fatalf("read parent OID: %d, %v", parent.RelID, err)
		}
		start.Tables = append(start.Tables, parent)
		start.Partitions = []collector.PartitionInfo{{ParentSchema: "public",
			ParentTable: "orders_group", ChildSchema: "public", ChildTable: rel}}
	}
	start.CollectedAt = end.Add(-span)
	start.System.RelationStatsEpoch = end.Add(-72 * time.Hour)
	last := &collector.Snapshot{
		CollectedAt: end, System: start.System, Queries: []collector.QueryStats{q},
		Tables:     append([]collector.TableStats(nil), start.Tables...),
		Indexes:    append([]collector.IndexStats(nil), start.Indexes...),
		Partitions: append([]collector.PartitionInfo(nil), start.Partitions...),
	}
	last.Tables[0].NTupIns += writes
	last.Tables[0].SeqScan += 900
	last.Tables[0].SeqTupRead += 45000000
	start.ObserveRelations(nil)
	last.ObserveRelations(start)
	return last
}

func decisionAdmission(t *testing.T, pool *pgxpool.Pool, s *collector.Snapshot) Admission {
	t.Helper()
	name := "public.orders"
	ddl := "CREATE INDEX CONCURRENTLY orders_by_customer ON public.orders (customer_id)"
	if len(s.Partitions) > 0 {
		name = "public.orders_group"
		ddl = "CREATE INDEX CONCURRENTLY grouped_customer ON public.orders_group (customer_id)"
	}
	o := pairedDecisionOptimizer(pool, s.Queries[0].QueryID)
	tc, ok, err := o.TableContext(t.Context(), s, name)
	if err != nil || !ok || !tc.WriteRateKnown || len(tc.Queries) != 1 {
		t.Fatalf("%s context: present %v, rate known %v, queries %d, error %v",
			name, ok, tc.WriteRateKnown, len(tc.Queries), err)
	}
	a := o.Admit(t.Context(), Recommendation{IndexType: "btree", DDL: ddl}, tc)
	if a.Rec.WhatIfMeasured != 1 || (a.Outcome != AdmitAccepted && a.Outcome != AdmitRejected) {
		t.Fatalf("%s candidate never reached the measured decision: %+v", name, a)
	}
	return a
}

// One active observed hour and 23 gaps cannot meet the 24-hour business
// gate. Replace the gaps with genuinely observed idle hours, holding query
// execution time fixed. The workload then saves 120,000 * .60 = 72,000 ms.
func TestImpactIntervalQuietVersusAbsent(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	snap := decisionSnapshot(t, pool, end, 26*time.Hour, 0, false)
	last := end.Add(-time.Hour)
	changeDecisionRows(t, pool, 23,
		"DELETE FROM sage.query_rollup_hourly WHERE queryid=11 AND hour<$1", last)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_hourly
		SET exec_ms=120000 WHERE queryid=11 AND hour=$1`, last)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
		SET sampled_exec_ms=120000, db_exec_ms=120000 WHERE hour=$1`, last)
	changeDecisionRows(t, pool, 23, `UPDATE sage.query_rollup_coverage
		SET snapshots=0, epoch_source='counters_only', sampled_queryids=0,
		    sampled_exec_ms=0, db_exec_ms=NULL, dealloc_delta=NULL WHERE hour<$1`, last)
	missing := decisionAdmission(t, pool, snap)
	r := missing.Rec
	if r.Validated || r.WhatIf == WhatIfVerified || r.Worth == nil || r.Worth.HoursSeen != 1 {
		t.Errorf("zero samples were counted as measured time: %+v, worth %+v", missing, r.Worth)
	}
	changeDecisionRows(t, pool, 23, `UPDATE sage.query_rollup_coverage
		SET snapshots=4, epoch_source='recorded', db_exec_ms=0, dealloc_delta=0
		WHERE hour<$1`, last)
	quiet := decisionAdmission(t, pool, snap)
	r = quiet.Rec
	if quiet.Outcome != AdmitAccepted || !r.Validated || r.WhatIf != WhatIfVerified ||
		r.Worth == nil || r.Worth.HoursSeen != 24 || r.Worth.SavedMsPerDay != 72000 ||
		r.Worth.WriteMsPerDay != 0 {
		t.Fatalf("lost genuine quiet hours: %+v, worth %+v", quiet, r.Worth)
	}
}

// Yesterday's query benefit is real, but the only compatible relation
// window contains no calls to that query. No compatible older table reading
// exists in the history store of this newly created database.
func TestImpactIntervalNoOldBenefitForRecentPrice(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	last := end.Add(-time.Hour)
	changeDecisionRows(t, pool, 1,
		"DELETE FROM sage.query_rollup_hourly WHERE queryid=11 AND hour=$1", last)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage SET sampled_queryids=0,
		sampled_exec_ms=0, db_exec_ms=0 WHERE hour=$1`, last)
	snap := decisionSnapshot(t, pool, end, time.Hour, 0, false)
	a := decisionAdmission(t, pool, snap)
	r := a.Rec
	if r.Validated || r.WhatIf == WhatIfVerified || r.WhatIfReason == "" || r.Worth == nil ||
		r.Worth.SavedMsPerDay > 0 && r.Worth.WriteMsPerDay >= 0 {
		t.Fatalf("old query benefit and a fresh price were paired: %+v, worth %+v", a, r.Worth)
	}
}

func setupDecisionPartition(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `CREATE TABLE public.orders_group
		(LIKE public.orders) PARTITION BY RANGE (id);
		CREATE TABLE public.orders_leaf PARTITION OF public.orders_group DEFAULT;
		INSERT INTO public.orders_group SELECT * FROM public.orders;
		ANALYZE public.orders_leaf; ANALYZE public.orders_group`)
	if err != nil {
		t.Fatalf("create partitioned control: %v", err)
	}
	changeDecisionRows(t, pool, 24, `INSERT INTO sage.query_rollup_hourly
		(queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
		 temp_blks_read,temp_blks_written,epoch_break,pairs)
		SELECT 12,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
		 temp_blks_read,temp_blks_written,epoch_break,pairs
		FROM sage.query_rollup_hourly WHERE queryid=11`)
	changeDecisionRows(t, pool, 24, `UPDATE sage.query_rollup_coverage
		SET sampled_exec_ms=40000, sampled_queryids=2, db_exec_ms=40000`)
}

// With the same measured work, partitioning must not bypass the price gate.
// Use one admission at each price to avoid any need to synthesize memory.
func TestImpactIntervalEqualParentEconomics(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	setupDecisionPartition(t, pool)
	for _, writes := range []int64{1000000, 4000000} {
		var control *Worth
		for _, parent := range []bool{false, true} {
			s := decisionSnapshot(t, pool, end, 26*time.Hour, writes, parent)
			a := decisionAdmission(t, pool, s)
			r, w := a.Rec, a.Rec.Worth
			if w == nil || w.HoursSeen != 24 || w.SavedMsPerDay != 288000 ||
				w.WriteMsPerDay <= 0 || len(w.Beneficiaries) != 1 || w.SizeBytes != 8192 {
				t.Errorf("parent=%v writes=%d lost measured costs: %+v", parent, writes, w)
				continue
			}
			if control != nil && math.Abs(w.WriteMsPerDay-control.WriteMsPerDay) > 1e-7 {
				t.Errorf("different charges for same work: %.3f vs %.3f",
					w.WriteMsPerDay, control.WriteMsPerDay)
			}
			control = w
			if writes == 1000000 {
				if a.Outcome != AdmitAccepted || !r.Validated || r.WhatIf != WhatIfVerified ||
					w.SavedMsPerDay < 2*w.WriteMsPerDay {
					t.Errorf("parent=%v lost eligible work: %+v", parent, a)
				}
			} else if a.Outcome != AdmitRejected || r.Validated || r.WhatIf != WhatIfRejected ||
				w.SavedMsPerDay >= 2*w.WriteMsPerDay {
				t.Errorf("parent=%v bypassed the two-times minimum: %+v", parent, a)
			}
		}
	}
}
