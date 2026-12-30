package analyzer

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Compare the disconnected route fixture with real apply statistics on the same CI major.
// Use only the fixture OID. Each test owns its subscriber and reads in separate statements
// after disablement. Concurrent claims have their own delivery tests.
func TestSubscriptionResetIdle(t *testing.T) {
	r := newRouteStores(t)
	p := r.source.a.pool
	major, oid := resetSubscriber(t, p, r.sub.Name)
	if oid != r.sub.OID {
		t.Fatalf("idle subscriber OID = %d, want %d", oid, r.sub.OID)
	}
	if major >= 15 {
		checkSubscriptionReset(t, p, major, oid, false)
	}
}

func TestSubscriptionResetAfterApplyError(t *testing.T) {
	f := newSubscriberFixture(t)
	major, oid := resetSubscriber(t, f.sub, f.subName)
	if major != f.version/10000 {
		t.Fatalf("subscriber major %d differs from fixture major %d", major, f.version/10000)
	}
	if major == 14 {
		return // resetSubscriber verified the absence of subscription counters.
	}
	start := readResetSample(t, f.sub, oid)
	if !start.enabled || start.apply != 0 || !start.syncClear {
		t.Fatalf("expected an enabled subscriber without initial errors, got %s", start)
	}
	mustExec(t, f.pub, "INSERT INTO m13_t VALUES (1)")
	waitFor(t, f.sub, "apply failure disabled the fixture subscriber",
		`SELECT ss.apply_error_count > 0 AND NOT s.subenabled
		   FROM pg_catalog.pg_stat_subscription_stats ss
		   JOIN pg_catalog.pg_subscription s ON s.oid=ss.subid WHERE ss.subid=$1`, oid)
	checkSubscriptionReset(t, f.sub, major, oid, true)
}

func resetSubscriber(t *testing.T, p *pgxpool.Pool, name string) (int, uint32) {
	t.Helper()
	const query = `SELECT current_setting('server_version_num')::int/10000, s.oid,
		to_regclass('pg_catalog.pg_stat_subscription_stats') IS NOT NULL
		FROM pg_catalog.pg_subscription s JOIN pg_catalog.pg_database d ON d.oid=s.subdbid
		WHERE s.subname=$1 AND d.datname=current_database()`
	var major int
	var oid uint32
	var hasStats bool
	err := p.QueryRow(t.Context(), query, name).Scan(&major, &oid, &hasStats)
	if err != nil || oid == 0 || major < 14 || hasStats != (major >= 15) {
		t.Fatalf("reset fixture PG%d oid=%d counters=%t error=%v", major, oid, hasStats, err)
	}
	if major == 14 {
		t.Log("subscription-reset PG14 counters=absent")
	}
	return major, oid
}

type resetSample struct {
	readAt    time.Time
	reset     *time.Time
	apply     int64
	enabled   bool
	syncClear bool
}

func (s resetSample) String() string {
	return fmt.Sprintf("{at=%v reset=%v apply=%d syncClear=%t enabled=%t}",
		s.readAt, s.reset, s.apply, s.syncClear, s.enabled)
}

func readResetSample(t *testing.T, p *pgxpool.Pool, oid uint32) resetSample {
	t.Helper()
	const query = `SELECT clock_timestamp(), ss.stats_reset, ss.apply_error_count, s.subenabled,
		CASE WHEN current_setting('server_version_num')::int >= 190000 THEN
			(to_jsonb(ss)->>'sync_table_error_count')::bigint = 0 AND
			(to_jsonb(ss)->>'sync_seq_error_count')::bigint = 0
		ELSE (to_jsonb(ss)->>'sync_error_count')::bigint = 0 END
		FROM pg_catalog.pg_stat_subscription_stats ss
		JOIN pg_catalog.pg_subscription s ON s.oid=ss.subid WHERE ss.subid=$1`
	var v resetSample
	err := p.QueryRow(t.Context(), query, oid).Scan(
		&v.readAt, &v.reset, &v.apply, &v.enabled, &v.syncClear)
	if err != nil {
		t.Fatalf("read subscription counters for fixture OID %d: %v", oid, err)
	}
	return v
}

func checkSubscriptionReset(t *testing.T, p *pgxpool.Pool, major int, oid uint32, live bool) {
	t.Helper()
	before := readResetSample(t, p, oid)
	if before.enabled || !before.syncClear || before.apply < 0 || (before.apply > 0) != live {
		t.Fatalf("PG%d live=%t expected disabled subscriber, got %s", major, live, before)
	}
	mustExec(t, p, "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)", oid)
	after := readResetSample(t, p, oid)
	t.Logf("subscription-reset PG%d live=%t before=%s after=%s",
		major, live, before, after)
	if after.enabled || after.apply != 0 || !after.syncClear {
		t.Fatalf("PG%d expected disabled subscriber and zero errors, got %s", major, after)
	}
	// An idle subscriber may have no statistics entry. Record the server's actual behavior.
	if after.reset == nil {
		if live || before.reset != nil {
			t.Fatalf("PG%d reset of existing subscription statistics returned NULL", major)
		}
		return
	}
	if !after.reset.After(before.readAt) || after.reset.After(after.readAt) {
		t.Fatalf("PG%d reset %v outside (%v, %v]", major, after.reset, before.readAt, after.readAt)
	}
}
