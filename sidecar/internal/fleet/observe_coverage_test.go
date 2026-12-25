package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentposture"
	"github.com/pg-sage/sidecar/internal/firstlook"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func observedInt(n int) *int { return &n }

func observation(at time.Time) store.ObserveMember {
	swept := at.Add(-time.Minute)
	return store.ObserveMember{
		ID: 9, Name: "sandbox", Tier: store.TierObserveOnly, Enabled: true, IdentityOK: true,
		RegisteredAt: at.Add(-time.Hour), SweepStatus: store.ObserveOK, SweptAt: &swept,
		Count: observedInt(0), Total: observedInt(7), Complete: observedInt(7),
		DiscoveryID: 9007199254740993, DiscoveryStatus: store.DiscoveryEnrolled,
		Owner: "new-team", Creator: "agent:builder", Source: "dev", SetName: "agent-created",
	}
}

func TestObserveCoverageHonestSweepStates(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	r := observation(at)
	c := assessObservation(r, at)
	if c.RegistrationID != "9" || c.DiscoveryID != "9007199254740993" ||
		c.Status != "ok" || c.ExposureFindings == nil || *c.ExposureFindings != 0 ||
		c.CoveragePct == nil || *c.CoveragePct != 100 || c.Limited || c.Overdue ||
		c.NextAction != "none" || c.Owner != "new-team" || c.Creator != "agent:builder" {
		t.Fatalf("fresh visit misrepresented: %+v", c)
	}
	r.Count = observedInt(3)
	c = assessObservation(r, at)
	if c.Urgency != "high" || c.NextAction != "review_exposure" ||
		*c.ExposureFindings != 3 || c.Reason == "" {
		t.Fatalf("lost exposure signal: %+v", c)
	}
	r.Total, r.Complete = nil, nil
	c = assessObservation(r, at)
	if c.CoveragePct != nil || !c.Limited || c.NextAction != "review_exposure" {
		t.Fatalf("invented a denominator or hid a known exposure: %+v", c)
	}
	r.Count = nil
	c = assessObservation(r, at)
	if c.Status != "unknown" || c.ExposureFindings != nil || !c.Limited ||
		c.NextAction != "check_coverage" {
		t.Fatalf("absent count was treated as a clean visit: %+v", c)
	}
	r.LastAt = r.SweptAt
	r.LastCount = observedInt(2)
	r.Total, r.Complete, r.Count = observedInt(7), observedInt(4), observedInt(0)
	c = assessObservation(r, at)
	if !c.Limited || c.CoveragePct == nil || *c.CoveragePct >= 100 ||
		c.ExposureFindings != nil || c.LastKnownExposureFindings == nil ||
		*c.LastKnownExposureFindings != 2 || c.Urgency != "high" {
		t.Fatalf("partial zero cleared unresolved exposure: %+v", c)
	}
}

func TestObserveCoverageTimingAndLifecycle(t *testing.T) {
	now := time.Now().UTC()
	grace := 2 * DefaultObserveInterval
	r := observation(now)
	r.SweptAt, r.SweepStatus = nil, ""
	r.RegisteredAt = now.Add(-grace + time.Microsecond)
	first := assessObservation(r, now)
	if first.Status != "never" || first.Overdue || first.NextAction != "await_sweep" ||
		first.Urgency != "none" || first.ExposureFindings != nil {
		t.Fatalf("new member got a premature alarm: %+v", first)
	}
	r.RegisteredAt = now.Add(-grace)
	if c := assessObservation(r, now); !c.Overdue || c.NextAction != "inspect_sweep" {
		t.Fatalf("missed first sweep did not surface: %+v", c)
	}
	r = observation(now)
	old := now.Add(-grace)
	r.SweptAt, r.Count = &old, observedInt(3)
	c := assessObservation(r, now)
	if c.Status != "stale" || !c.Overdue || c.ExposureFindings != nil ||
		c.LastKnownExposureFindings == nil || *c.LastKnownExposureFindings != 3 ||
		c.LastObservedAt == nil || !c.LastObservedAt.Equal(old) {
		t.Fatalf("stale measurement looked current: %+v", c)
	}
	r.LastAt, r.LastCount = r.SweptAt, r.Count
	for _, state := range []string{"failed", "unreachable"} {
		r.SweepStatus = state
		c = assessObservation(r, now)
		if c.Status != state || c.ExposureFindings != nil || c.Urgency != "high" ||
			c.LastKnownExposureFindings == nil || *c.LastKnownExposureFindings != 3 {
			t.Fatalf("outage erased the previous exposure: %+v", c)
		}
	}
}

func TestObserveCoverageRegistrationReplacement(t *testing.T) {
	now := time.Now().UTC()
	for _, s := range []string{"disabled", "full", "identity_mismatch"} {
		r := observation(now)
		r.LastCount, r.Count, r.LastAt = observedInt(5), observedInt(6), r.SweptAt
		r.Enabled, r.IdentityOK = s != "disabled", s != "identity_mismatch"
		if s == "full" {
			r.Tier = store.TierFull
		}
		c := assessObservation(r, now)
		if c.Status != s || c.ExposureFindings != nil || c.LastKnownExposureFindings != nil ||
			c.SweptAt != nil || c.TTLReview || (s != "full" && c.DiscoveryID != "") {
			t.Fatalf("old evidence leaked into %q: %+v", s, c)
		}
		if s == "identity_mismatch" && (c.Creator != "" || c.NextAction != "verify_identity") {
			t.Fatalf("mismatched discovery became actionable: %+v", c)
		}
	}
}

func TestObserveCoverageTTLExactBoundaries(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct {
		left   time.Duration
		want   string
		review bool
	}{
		{-time.Second, "expired", true}, {0, "expired", true},
		{time.Microsecond, "due", true}, {24 * time.Hour, "due", true},
		{24*time.Hour + time.Microsecond, "active", false},
	} {
		r := observation(at)
		exp := at.Add(tc.left)
		r.ExpiresAt = &exp
		c := assessObservation(r, at)
		if c.TTLState != tc.want || c.TTLReview != tc.review ||
			(c.NextAction == "review_ttl") != tc.review {
			t.Fatalf("time left %v: %+v", tc.left, c)
		}
		r.AdoptedAt, r.CensusTTL, r.DiscoveryStatus = &at, true, store.DiscoveryAdopted
		if c = assessObservation(r, at); c.TTLReview || c.TTLState != "adopted" {
			t.Fatalf("adoption did not retire a stale proposal: %+v", c)
		}
	}
}

func TestObserveCoverageUsesExposureDetectorDenominator(t *testing.T) {
	var report firstlook.Report
	for _, rule := range agentposture.ExposureDetectors {
		report.Checks = append(report.Checks, firstlook.Check{Rule: rule,
			Section: firstlook.SectionAgentPosture, Status: firstlook.CheckOK})
	}
	n := len(report.Checks)
	report.Checks[0].Status = firstlook.CheckDegraded
	report.Checks[1].Truncated = true
	report.Checks = append(report.Checks, report.Checks[2],
		firstlook.Check{Rule: "not-posture", Status: firstlook.CheckOK})
	got, err := observeGrade(rubric.Inputs{Now: time.Now()}, report)
	var detail ObserveGradeDetail
	if err != nil || json.Unmarshal(got.Detail, &detail) != nil ||
		detail.ExposureComplete != n-2 || detail.ExposureTotal != n {
		t.Fatalf("bad detector denominator %d/%d: %v", detail.ExposureComplete,
			detail.ExposureTotal, err)
	}
}

type observationRows struct {
	rows  []store.ObserveMember
	err   error
	calls int
}

func (r *observationRows) ObserveMembers(context.Context, int64, time.Time) (
	[]store.ObserveMember, error) {
	r.calls++
	return r.rows, r.err
}

func TestObserveCoverageBoundedBulkRead(t *testing.T) {
	now := time.Now().UTC()
	st := &observationRows{}
	for i := 1; i <= 2051; i++ {
		r := observation(now)
		r.ID = int64(i)
		st.rows = append(st.rows, r)
	}
	res, err := ReadObserveCoverage(t.Context(), st, 0, now)
	if err != nil || !res.Truncated || !res.Partial || len(res.Members) != 2050 ||
		res.Members[2049].RegistrationID != strconv.Itoa(2050) || st.calls != 1 {
		t.Fatalf("count %d reads %d cut %v partial %v, err %v", len(res.Members),
			st.calls, res.Truncated, res.Partial, err)
	}
	st.err = context.DeadlineExceeded
	got, err := ReadObserveCoverage(t.Context(), st, 0, now)
	if !errors.Is(err, context.DeadlineExceeded) || len(got.Members) != 0 {
		t.Fatalf("failed metadata looked valid: %d rows %v", len(got.Members), err)
	}
}

func TestObserveCoverageRejectsImpossibleMeasurements(t *testing.T) {
	now := time.Now().UTC()
	for _, total := range []int{0, -1, 5} {
		r := observation(now)
		r.Total, r.Complete = observedInt(total), observedInt(6)
		c := assessObservation(r, now)
		if c.CoveragePct != nil || c.ExposureFindings != nil || !c.Limited ||
			c.NextAction != "check_coverage" {
			t.Errorf("impossible ratio with %d expected checks: %+v", total, c)
		}
	}
	for _, delta := range []time.Duration{time.Hour, -2 * time.Hour} {
		r := observation(now)
		wrong := now.Add(delta)
		r.SweptAt, r.LastAt, r.LastCount = &wrong, &wrong, observedInt(9)
		c := assessObservation(r, now)
		if c.Status != "unknown" || c.ExposureFindings != nil || c.LastKnownExposureFindings != nil ||
			!c.Limited || c.NextAction != "check_coverage" {
			t.Errorf("out-of-lifetime readings treated as real: %+v", c)
		}
	}
	if _, err := ReadObserveCoverage(t.Context(), nil, 0, now); err == nil {
		t.Fatal("nil reader reported clean fleet")
	}
}

func TestObserveCoverageDefaultVisitOnPostgres(t *testing.T) {
	meta, ds := observeMeta(t)
	dsn := testdb.CreateDatabase(t, "observe_default")
	id := observeMember(t, ds, "current-member", dsn)
	ctx := t.Context()
	round, err := NewObserveSweeper(ds, ObserveOptions{}).SweepRound(ctx)
	if err != nil || round.Failed != 0 || round.OK != 1 || round.Unreachable != 0 {
		t.Fatalf("sweep %+v: %v", round, err)
	}
	r := store.NewDiscoveryStore(meta)
	got, err := ReadObserveCoverage(ctx, r, int64(id), time.Now().UTC())
	if err != nil || got.Partial || len(got.Members) != 1 {
		t.Fatalf("unreadable inventory %+v: %v", got, err)
	}
	c := got.Members[0]
	if c.Status != "ok" || c.CoveragePct == nil || *c.CoveragePct != 100 ||
		c.ExposureFindings == nil || c.SweptAt == nil || c.DiscoveryID != "" {
		t.Fatalf("default exposure detectors did not run: %+v", c)
	}
	assertNothingWritten(t, dsn)
}

func TestObserveCoverageIgnoresWithdrawnMemberDuringVisit(t *testing.T) {
	f := newFakeObserveStore(1)
	f.recordErr = store.ErrNotFound
	called := false
	opts := ObserveOptions{
		Visit: func(context.Context, store.DatabaseRecord, string) (ObserveGrade, error) {
			return ObserveGrade{Activity: &ObserveActivity{}}, nil
		},
		Activity: func(context.Context, string, *int64, *int64, time.Time) error {
			called = true
			return nil
		},
	}
	round, err := NewObserveSweeper(f, opts).SweepRound(t.Context())
	if err != nil || round.OK != 1 || called {
		t.Fatalf("withdrawn member affected the census or failed the round: %+v %v %t",
			round, err, called)
	}
	f.recordErr = context.DeadlineExceeded
	_, err = NewObserveSweeper(f, opts).SweepRound(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("real persistence failure was suppressed: %v %t", err, called)
	}
}

func TestObserveCoverageScopedReadViewCannotRetrieveMetadata(t *testing.T) {
	var m DatabaseManager
	r := &observationRows{}
	m.SetObserveReader(r)
	v := m.ReadView(map[string]bool{"x": true})
	v.SetObserveReader(r)
	if m.ObserveReader() != r || v.ObserveReader() != nil {
		t.Fatal("metadata reader crossed permission boundary")
	}
}
