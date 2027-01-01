package optimizer

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Take a real opening reading after setup. Provisioning writes are not part
// of the day's reads. Test databases are disposable and own the named objects.
func fixtureCounters(t *testing.T, pool *pgxpool.Pool, schema, rel string) *collector.Snapshot {
	t.Helper()
	if err := testdb.FlushIdleSessions(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	ts := collector.TableStats{SchemaName: schema, RelName: rel}
	err := pool.QueryRow(t.Context(), `SELECT relid, seq_scan, seq_tup_read,
		coalesce(idx_scan,0), coalesce(idx_tup_fetch,0), n_tup_ins, n_tup_upd,
		n_tup_hot_upd, n_tup_del, n_live_tup
		FROM pg_catalog.pg_stat_user_tables WHERE schemaname=$1 AND relname=$2`,
		schema, rel).Scan(&ts.RelID, &ts.SeqScan, &ts.SeqTupRead, &ts.IdxScan,
		&ts.IdxTupFetch, &ts.NTupIns, &ts.NTupUpd, &ts.NTupHotUpd, &ts.NTupDel,
		&ts.NLiveTup)
	if err != nil || ts.RelID == 0 {
		t.Fatalf("read %s.%s counters: %v, OID %d", schema, rel, err, ts.RelID)
	}
	s := &collector.Snapshot{Tables: []collector.TableStats{ts}}
	rows, err := pool.Query(t.Context(), `SELECT s.indexrelid, s.indexrelname,
		s.idx_scan, s.idx_tup_read, s.idx_tup_fetch, i.indisvalid, i.indisunique,
		i.indisprimary, pg_catalog.pg_get_indexdef(s.indexrelid)
		FROM pg_catalog.pg_stat_user_indexes s JOIN pg_catalog.pg_index i USING (indexrelid)
		WHERE s.relid=$1 ORDER BY s.indexrelid`, ts.RelID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		ix := collector.IndexStats{SchemaName: schema, RelName: rel}
		if err := rows.Scan(&ix.IndexRelID, &ix.IndexRelName, &ix.IdxScan, &ix.IdxTupRead,
			&ix.IdxTupFetch, &ix.IsValid, &ix.IsUnique, &ix.IsPrimary, &ix.IndexDef); err != nil {
			t.Fatal(err)
		}
		s.Indexes = append(s.Indexes, ix)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return s
}

// A rollup pair can start before its credited hour. At the two-hour
// lookback and at the day's start, each fixture has the same setup counters.
// A new observer must be able to use those compatible stored measurements.
func pricedFixtureDay(t *testing.T, pool *pgxpool.Pool,
	before, after *collector.Snapshot) collector.TableStats {
	t.Helper()
	end := after.CollectedAt.UTC().Truncate(time.Hour)
	earlier := *before
	storeDayOpening(t, pool, &earlier, end)
	after.CollectedAt = end
	after.System.RelationStatsEpoch = earlier.System.RelationStatsEpoch
	return observeFixtureDay(t, before, after)
}

// Use the same simulated day as the 24 hourly workload buckets. The time
// is simulated even for tests that read both counter samples from PostgreSQL.
func observeFixtureDay(t *testing.T, before, after *collector.Snapshot) collector.TableStats {
	t.Helper()
	before.CollectedAt = after.CollectedAt.Add(-24 * time.Hour)
	before.System.RelationStatsEpoch = after.System.RelationStatsEpoch
	before.ObserveRelations(nil)
	after.ObserveRelations(before)
	delta, _, elapsed := after.Tables[0].Activity(0)
	if elapsed != 24*time.Hour || delta.RelID != before.Tables[0].RelID {
		t.Fatalf("fixture changed identity or lacks a full day: %d -> %d, %v",
			before.Tables[0].RelID, after.Tables[0].RelID, elapsed)
	}
	return delta
}

func TestImpactIntervalRestartWithLiveCounters(t *testing.T) {
	pool := floorDatabase(t, false)
	before := fixtureCounters(t, pool, "public", "orders")
	if before.Tables[0].NTupIns < 50000 || len(before.Indexes) != 1 {
		t.Fatalf("need the setup writes and primary key: %+v", before.Tables[0])
	}
	var n int
	err := pool.QueryRow(t.Context(), "SELECT count(*) FROM public.orders WHERE total>0").Scan(&n)
	if err != nil || n != 50000 {
		t.Fatalf("expected a full scan of orders, got %d: %v", n, err)
	}
	after := fixtureCounters(t, pool, "public", "orders")
	after.CollectedAt = time.Now().UTC()
	after.System.RelationStatsEpoch = after.CollectedAt.Add(-48 * time.Hour)
	delta := observeFixtureDay(t, before, after)
	if delta.NTupIns != 0 || delta.SeqTupRead < 50000 || impactPrice(impactContext(after)) != 0 {
		t.Fatalf("interval included setup or missed the scan: %+v", delta)
	}
	restarted := fixtureCounters(t, pool, "public", "orders")
	restarted.CollectedAt, restarted.System = after.CollectedAt.Add(time.Hour), after.System
	restarted.ObserveRelations(nil)
	requireImpactHold(t, impactContext(restarted))
}

// The floor, operator class and memory fixtures supply synthetic sequential
// scans, with no writes in the measured day. Add only their stated activity
// to a real post-load observation. Preserve the original size and row estimates.
func modelFixtureScans(t *testing.T, pool *pgxpool.Pool, snap *collector.Snapshot) {
	t.Helper()
	model := snap.Tables[0]
	before := fixtureCounters(t, pool, model.SchemaName, model.RelName)
	base := before.Tables[0]
	if base.NTupIns < model.NLiveTup || model.SeqScan == 0 {
		t.Fatalf("missing initial load or expected scans: %+v, %+v", base, model)
	}
	closing := base
	closing.NLiveTup, closing.TableBytes = model.NLiveTup, model.TableBytes
	closing.SeqScan += model.SeqScan
	closing.SeqTupRead += model.SeqTupRead
	snap.Tables[0] = closing
	snap.Indexes = append([]collector.IndexStats(nil), before.Indexes...)
	delta := pricedFixtureDay(t, pool, before, snap)
	if delta.SeqScan != model.SeqScan || delta.SeqTupRead != model.SeqTupRead ||
		delta.NTupIns != 0 || delta.NTupUpd != 0 || delta.NTupDel != 0 {
		t.Fatalf("interval lost modelled reads or included setup writes: %+v", delta)
	}
}
