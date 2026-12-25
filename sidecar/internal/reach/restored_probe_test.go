package reach

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestReachRecoveryWaitsAFullMinuteAfterRestart(t *testing.T) {
	t.Parallel()
	at := time.Unix(5000, 0).UTC()
	p := Resume(at, Password)
	if s := p.Last(); !s.Open || !s.Down || s.Since != at || s.Cause != Password {
		t.Fatalf("lost sealed report: %+v", s)
	}
	retry := at.Add(time.Hour)
	s := p.Observe(retry, retry, "")
	if s.Down || !s.Open || s.Closed || s.Recovered != retry {
		t.Fatalf("first usable sign-in must precede a recovery notice: %+v", s)
	}
	p.Restore(retry, Refused)
	if p.Last() != s {
		t.Fatal("stale report displaced a live observation")
	}
	early := retry.Add(time.Minute - time.Nanosecond)
	if s = p.Observe(early, early, ""); !s.Open || s.Closed {
		t.Fatalf("premature recovery %+v", s)
	}
	due := retry.Add(time.Minute)
	if s = p.Observe(due, due, ""); s.Open || !s.Closed || s.Since != at || s.Recovered != retry {
		t.Fatalf("recovery lost its original times: %+v", s)
	}
	control := Resume(time.Time{}, Permission)
	control.Restore(time.Time{}, Full)
	if control.Last() != (Status{}) {
		t.Fatal("empty startup state invented an outage")
	}
	control.Restore(at, Certificate)
	if s = control.Last(); !s.Open || s.Down || s.Cause != Certificate || s.Since != at {
		t.Fatalf("late restore must await live evidence: %+v", s)
	}
}

func TestReachAdviceDistinguishesServerFromMonitoringTrouble(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cause        Cause
		signal, hint string
	}{
		{Full, "connections_full", "no free connections"},
		{Password, "cannot_sign_in", "password"},
		{Permission, "cannot_sign_in", "server still lets"},
		{Certificate, "cannot_sign_in", "certificate"},
		{Address, "database_unreachable", "address"},
		{Timeout, "database_unreachable", "network path"},
		{Starting, "database_unreachable", "two minutes"},
		{Missing, "database_unreachable", "still exists"},
		{Refused, "database_unreachable", "server is running"},
		{Unknown, "database_unreachable", "server is running"},
	} {
		s := tc.cause.Sentence("myshop")
		if !strings.Contains(s, "myshop") || !strings.Contains(s, tc.hint) ||
			tc.cause.Signal() != tc.signal {
			t.Errorf("%s: %q, %s", tc.cause, s, tc.cause.Signal())
		}
	}
}

func TestReachContainerFlagRequiresExplicitImageValue(t *testing.T) {
	for _, value := range []string{"1", "0", "true", ""} {
		t.Setenv("SAGE_IN_CONTAINER", value)
		if InContainer() != (value == "1") {
			t.Fatalf("wrong container detection for %q", value)
		}
	}
}

func TestReachProbeUsesASecondLiveConnectionAndUnbindsOnShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "reach"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := CheckOpen(ctx, conn.Conn(), Endpoint{})
	conn.Release()
	if err != nil || result != (Reason{}) {
		t.Fatalf("direct postgres connection: %+v %v", result, err)
	}
	if err := read(ctx, pool, true); err != nil {
		t.Fatalf("fresh retry did not use a working sibling: %v", err)
	}
	p := new(Probe)
	var got Status
	p.Run(ctx, pool, func(s Status) {
		got = Snapshot(pool)
		cancel()
		if got != s {
			t.Errorf("different live snapshot: %+v %+v", got, s)
		}
	})
	if got.Checked.IsZero() || got.Down || got.Cause != "" || Snapshot(pool) != (Status{}) {
		t.Fatalf("wrong probe result or stale binding: %+v", got)
	}
	if err := read(ctx, pool, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled probe returned %v", err)
	}
}
