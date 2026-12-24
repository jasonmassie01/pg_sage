package store

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Claims, rank limits and retention depend on the entire table. Use a clean
// database instead of deleting rows other suites might still be reading.
func newLifecyclePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.CreateDatabase(t, "store_lifecycle")
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func lifecycleDatabases(t *testing.T, pool *pgxpool.Pool) *DatabaseStore {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return NewDatabaseStore(pool, key)
}

// A stale retry must not change the policy of an enrolled member. The source
// credential record itself is already managed and must never be claimed.
func TestDiscoveryFromListingThroughAdoption(t *testing.T) {
	ctx, pool := t.Context(), newLifecyclePool(t)
	d, db := NewDiscoveryStore(pool), lifecycleDatabases(t, pool)
	from, err := db.Create(ctx, validInput(), 1)
	if err != nil || from <= 0 {
		t.Fatalf("source id = %d, %v", from, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	verifyDiscoveryRun(t, d, now)
	rows := listDiscoveryCandidates(t, d, now)
	verifyClaimExclusion(t, d, rows, now)
	c := rows[2]
	id := enrollCandidateMember(t, db, from, c, now)
	if err := d.MarkEnrolled(ctx, c.ID, id); err != nil {
		t.Fatal(err)
	}
	if err := d.MarkEnrolled(ctx, c.ID, id); !errors.Is(err, ErrValidation) {
		t.Fatalf("claim replay = %v", err)
	}
	changed := DiscoveredCandidate{ExternalID: c.ExternalID, Host: c.Host, Port: c.Port,
		DBName: c.DBName, Creator: "other", SetName: "other", Tags: map[string]string{"env": "other"}}
	n, err := d.Upsert(ctx, "qa", "owner", []DiscoveredCandidate{changed}, now.Add(-time.Hour))
	if err != nil || n != 0 {
		t.Fatalf("replay added %d, %v", n, err)
	}
	got, err := d.PendingGrades(ctx)
	if err != nil || len(got) != 1 || got[0].ID != c.ID || got[0].Creator != "qa-role" ||
		got[0].SetName != "batch" || got[0].Tags["env"] != "qa" || !got[0].LastSeen.Equal(now) {
		t.Fatalf("enrollment provenance = %+v, %v", got, err)
	}
	verifyDiscoveryGrades(t, d, c.ID, now)
	verifyDiscoveryOwnerActions(t, d, db, c.ID, id, now)
	verifyGoneAndIgnored(t, d, now, rows)
}

func verifyDiscoveryRun(t *testing.T, d *DiscoveryStore, now time.Time) {
	ctx := t.Context()
	if err := d.RecordSourceRun(ctx, "qa", 3, nil, now); err != nil {
		t.Fatal(err)
	}
	fail := errors.New(strings.Repeat("e", 1001))
	if err := d.RecordSourceRun(ctx, "qa", 0, fail, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	src, err := d.Sources(ctx)
	if err != nil || len(src) != 1 || src[0].Source != "qa" || src[0].LastCount != 3 ||
		src[0].LastSuccessAt == nil || !src[0].LastSuccessAt.Equal(now) ||
		!src[0].LastRunAt.Equal(now.Add(time.Minute)) || len(src[0].LastError) != 1000 {
		t.Fatalf("last successful listing after failure = %+v, %v", src, err)
	}
	if err := d.RecordSourceRun(ctx, "qa", 0, nil, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	src, err = d.Sources(ctx)
	if err != nil || len(src) != 1 || src[0].LastCount != 0 || src[0].LastError != "" {
		t.Fatalf("empty successful listing = %+v, %v", src, err)
	}
}

func listDiscoveryCandidates(t *testing.T, d *DiscoveryStore, now time.Time) []DiscoveredRow {
	ctx := t.Context()
	in := validInput()
	cands := []DiscoveredCandidate{
		{ExternalID: "manual", Host: in.Host, Port: in.Port, DBName: in.DatabaseName},
		{ExternalID: "billing", Host: in.Host, Port: in.Port, DBName: "billing", SetName: "batch"},
		{ExternalID: "orders", Host: in.Host, Port: in.Port, DBName: "orders", SetName: "batch",
			CreatedAt: now.Add(-time.Minute), Creator: "qa-role", Tags: map[string]string{"env": "qa"}},
	}
	if n, err := d.Upsert(ctx, "qa", "owner", nil, now); err != nil || n != 0 {
		t.Fatalf("empty listing = %d, %v", n, err)
	}
	if n, err := d.Upsert(ctx, "qa", "owner", cands, now); err != nil || n != 3 {
		t.Fatalf("new listing = %d, %v", n, err)
	}
	rows, err := d.List(ctx)
	if err != nil || len(rows) != 3 || !rows[0].AlreadyManaged || rows[1].AlreadyManaged ||
		rows[1].Status != DiscoveryCandidate || rows[2].ExternalID != "orders" {
		t.Fatalf("listed candidates = %+v, %v", rows, err)
	}
	return rows
}

func verifyClaimExclusion(t *testing.T, d *DiscoveryStore, rows []DiscoveredRow, now time.Time) {
	ctx := t.Context()
	if _, err := d.ClaimSet(ctx, "qa", "batch", "invalid", 1, 1, now); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid tier error = %v", err)
	}
	type result struct {
		rows []DiscoveredRow
		err  error
	}
	ch := make(chan result, 2)
	for range 2 {
		go func() { r, err := d.Claim(ctx, "qa", 2, 1, now); ch <- result{r, err} }()
	}
	a, b := <-ch, <-ch
	claimed := append(a.rows, b.rows...)
	if a.err != nil || b.err != nil || len(claimed) != 1 || claimed[0].ID != rows[1].ID ||
		claimed[0].Status != DiscoveryEnrolling {
		t.Fatalf("claims under one-member cap = %+v, %v, %v", claimed, a.err, b.err)
	}
	at := now.Add(staleClaim)
	if c, err := d.Claim(ctx, "qa", 1, 1, at); err != nil || len(c) != 0 {
		t.Fatalf("at lease boundary = %+v, %v", c, err)
	}
	at = at.Add(time.Microsecond)
	if c, err := d.Claim(ctx, "qa", 1, 1, at); err != nil || len(c) != 1 || c[0].ID != rows[1].ID {
		t.Fatalf("stale claim = %+v, %v", c, err)
	}
	if err := d.Release(ctx, rows[1].ID, "unreachable"); err != nil {
		t.Fatal(err)
	}
	if err := d.Release(ctx, rows[1].ID, "replay"); !errors.Is(err, ErrValidation) {
		t.Fatalf("repeat release error = %v", err)
	}
	c, err := d.ClaimSet(ctx, "qa", "batch", TierObserveOnly, 2, 1, at)
	if err != nil || len(c) != 1 || c[0].ID != rows[2].ID {
		t.Fatalf("untried before released = %+v, %v", c, err)
	}
}

func enrollCandidateMember(t *testing.T, db *DatabaseStore, from int, c DiscoveredRow,
	now time.Time) int {
	ctx := t.Context()
	expiry := now.Add(time.Hour)
	invalid := []DiscoveredMember{
		{}, {Source: c.Source}, {Source: c.Source, Owner: c.Owner},
		{Source: c.Source, Owner: c.Owner, ExpiresAt: expiry, Tier: "unsafe"},
	}
	for i, m := range invalid {
		if id, err := db.CreateDiscovered(ctx, from, m); id != 0 || !errors.Is(err, ErrValidation) {
			t.Fatalf("bad member #%d = %d, %v", i, id, err)
		}
	}
	m := DiscoveredMember{Name: "qa-orders", DatabaseName: c.DBName, Source: c.Source, Owner: c.Owner,
		ExpiresAt: expiry, Tier: TierObserveOnly, Tags: map[string]string{"discovered_from": "spoof"}}
	missing, err := db.CreateDiscovered(ctx, -1, m)
	if missing != 0 || !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing credential member = %d, %v", missing, err)
	}
	id, err := db.CreateDiscovered(ctx, from, m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.Get(ctx, id)
	if err != nil || got == nil || got.RunsRuntime() || got.MaxConnections != 1 ||
		got.Tier != TierObserveOnly || got.Tags["discovered_from"] != validInput().Name ||
		got.TrustLevel != "observation" || got.ExecutionMode != "approval" ||
		got.ExpiresAt == nil || !got.ExpiresAt.Equal(expiry) || got.Owner != c.Owner {
		t.Fatalf("credentials and tier on discovery = %+v, %v", got, err)
	}
	if err := db.DisableDiscovered(ctx, from); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabling manual member = %v", err)
	}
	return id
}

func verifyDiscoveryGrades(t *testing.T, d *DiscoveryStore, id int64, now time.Time) {
	ctx := t.Context()
	if err := d.MarkMilestone(ctx, id, "invalid", now); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown milestone = %v", err)
	}
	if err := d.MarkMilestone(ctx, -1, MilestoneBaseline, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing member = %v", err)
	}
	for _, m := range []Milestone{MilestoneEnrolled, MilestoneGradeRequested, MilestoneFirstGraded} {
		if err := d.MarkMilestone(ctx, id, m, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.MarkMilestone(ctx, id, MilestoneEnrolled, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	end := now.Add(24 * time.Hour)
	before, err := d.EnrollStats(ctx, end.Add(-time.Microsecond))
	if err != nil || len(before) != 1 || before[0].Eligible != 0 || before[0].P50Seconds != 60 {
		t.Fatalf("before baseline window = %+v, %v", before, err)
	}
	if err := d.MarkMilestone(ctx, id, MilestoneBaseline, end); err != nil {
		t.Fatal(err)
	}
	pending, err := d.PendingGrades(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after grade = %+v, %v", pending, err)
	}
	got, err := d.EnrollStats(ctx, end)
	want := EnrollStat{Set: "batch", Enrolled: 1, P50Seconds: 60, P95Seconds: 60,
		Eligible: 1, AtBaseline: 1}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("baseline at exactly 24 hours = %+v, %v", got, err)
	}
	got, err = d.EnrollStats(ctx, now.Add(30*24*time.Hour+time.Microsecond))
	if err != nil || len(got) != 0 {
		t.Fatalf("expired cohort = %+v, %v", got, err)
	}
}

func verifyDiscoveryOwnerActions(t *testing.T, d *DiscoveryStore, db *DatabaseStore,
	rowID int64, id int, now time.Time) {
	ctx := t.Context()
	for _, h := range []int{0, 721} {
		if _, err := d.ExtendTTL(ctx, rowID, h, 0); !errors.Is(err, ErrValidation) {
			t.Fatalf("extension %dh = %v", h, err)
		}
	}
	expires, err := d.ExtendTTL(ctx, rowID, 720, 0)
	if err != nil || !expires.Equal(now.Add(721*time.Hour)) {
		t.Fatalf("extension = %v, %v", expires, err)
	}
	due, err := d.DueForExpiry(ctx, expires)
	if err != nil || len(due) != 1 || due[0].ID != rowID {
		t.Fatalf("due at expiry = %+v, %v", due, err)
	}
	const trust = `UPDATE sage.databases SET trust_level='advisory' WHERE id=$1`
	_, err = db.pool.Exec(ctx, trust, id)
	if !errors.Is(DiscoveredTrustError(err), ErrDiscoveredTrust) {
		t.Fatalf("escalation before adoption = %v", err)
	}
	if err := d.Adopt(ctx, rowID, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.Adopt(ctx, rowID, 0); !errors.Is(err, ErrValidation) {
		t.Fatalf("replay adoption = %v", err)
	}
	if _, err := db.pool.Exec(ctx, trust, id); err != nil {
		t.Fatal(err)
	}
	got, err := db.Get(ctx, id)
	if err != nil || got == nil || got.ExpiresAt != nil || got.AdoptedAt == nil ||
		got.TrustLevel != "advisory" {
		t.Fatalf("after adoption = %+v, %v", got, err)
	}
	due, err = d.DueForExpiry(ctx, expires)
	if err != nil || len(due) != 0 {
		t.Fatalf("due after adoption = %+v, %v", due, err)
	}
	var count int
	err = db.pool.QueryRow(ctx, `SELECT count(*) FROM sage.config_audit
   WHERE key='fleet.discovery.adopted' AND new_value='qa/orders'
   AND database_id=$1 AND old_value='enrolled'`, id).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("adoption audit count = %d, %v", count, err)
	}
}

func verifyGoneAndIgnored(t *testing.T, d *DiscoveryStore, now time.Time, rows []DiscoveredRow) {
	ctx := t.Context()
	if err := d.Ignore(ctx, -1, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ignore missing = %v", err)
	}
	if err := d.Ignore(ctx, rows[1].ID, 0); err != nil {
		t.Fatal(err)
	}
	if gone, err := d.MarkGone(ctx, "qa", now); err != nil || len(gone) != 0 {
		t.Fatalf("gone at last_seen = %+v, %v", gone, err)
	}
	gone, err := d.MarkGone(ctx, "qa", now.Add(time.Microsecond))
	if err != nil || len(gone) != 2 || gone[0].ID != rows[0].ID || gone[1].ID != rows[2].ID ||
		gone[1].Status != DiscoveryGone {
		t.Fatalf("gone after last_seen = %+v, %v", gone, err)
	}
	if err := d.SetStatus(ctx, rows[0].ID, DiscoveryExpired, "expired"); err != nil {
		t.Fatal(err)
	}
	got, err := d.List(ctx)
	if err != nil || len(got) != 3 || got[0].Status != DiscoveryExpired ||
		got[0].LastError != "expired" ||
		got[1].Status != DiscoveryIgnored || got[2].Status != DiscoveryGone {
		t.Fatalf("terminal statuses = %+v, %v", got, err)
	}
}

func TestDiscoveryCancellationLeavesNoClaim(t *testing.T) {
	d := NewDiscoveryStore(newLifecyclePool(t))
	now := time.Now().UTC().Truncate(time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := []DiscoveredCandidate{{ExternalID: "only", Host: "test", Port: 5432, DBName: "one"}}
	if n, err := d.Upsert(t.Context(), "qa", "owner", c, now); err != nil || n != 1 {
		t.Fatalf("seed = %d, %v", n, err)
	}
	_, claim := d.Claim(ctx, "qa", 1, 1, now)
	_, upsert := d.Upsert(ctx, "qa", "owner", c, now)
	_, gone := d.MarkGone(ctx, "qa", now.Add(time.Hour))
	_, list := d.List(ctx)
	_, sources := d.Sources(ctx)
	_, pending := d.PendingGrades(ctx)
	_, due := d.DueForExpiry(ctx, now)
	_, stats := d.EnrollStats(ctx, now)
	for op, err := range map[string]error{
		"claim": claim, "upsert": upsert, "gone": gone, "list": list, "sources": sources,
		"pending": pending, "due": due, "stats": stats, "adopt": d.Adopt(ctx, 1, 0),
		"release": d.Release(ctx, 1, "cancel"), "run": d.RecordSourceRun(ctx, "qa", 1, nil, now),
		"grade": d.MarkMilestone(ctx, 1, MilestoneFirstGraded, now),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled %s = %v", op, err)
		}
	}
	rows, err := d.Claim(t.Context(), "qa", 1, 1, now)
	if err != nil || len(rows) != 1 || rows[0].ExternalID != "only" || rows[0].FirstGradedAt != nil {
		t.Fatalf("claim after cancellation = %+v, %v", rows, err)
	}
}
