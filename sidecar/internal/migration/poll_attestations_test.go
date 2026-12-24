package migration

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/rca"
)

// coverageDetector polls ddls through analyze into sink.
func coverageDetector(ddls *[]activeDDL, sink FindingSink,
	analyze func() (*rca.Incident, error)) *Detector {
	cfg := &config.MigrationConfig{Enabled: true, ActivityPolling: true}
	adv := NewAdvisor(nil, cfg, 170000, "db1", nopMigrationLog, nil)
	d := NewDetector(nil, adv, cfg, nopMigrationLog)
	if sink != nil {
		d = d.WithFindingSink(sink)
	}
	d.activity = fixedActivity(ddls)
	d.analyze = func(context.Context, activeDDL) (*rca.Incident, *DDLRisk, error) {
		inc, err := analyze()
		return inc, nil, err
	}
	return d
}

func assertCoverage(t *testing.T, d *Detector, state string, after time.Time) {
	t.Helper()
	c := d.ReviewCoverage()
	if c.State != state || c.Producer != "migration" ||
		!slices.Equal(c.Categories, []string{SafetyFindingCategory}) {
		t.Fatalf("coverage = %+v, want state %q for migration_safety", c, state)
	}
	if state != "" && (c.At.Before(after) || c.At.After(time.Now()) || c.TTL <= 0) {
		t.Fatalf("coverage at=%v ttl=%v, want a poll after %v", c.At, c.TTL, after)
	}
}

// review-rest-01: a healthy activity poll is the evidence that no risky
// DDL is in flight, so it must attest migration_safety; otherwise the
// check can never pass.
func TestDetectorAttestsHealthyPoll(t *testing.T) {
	var ddls []activeDDL
	d := coverageDetector(&ddls, newMemorySink(), func() (*rca.Incident, error) {
		return nil, nil
	})
	assertCoverage(t, d, "", time.Time{})
	start := time.Now()
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertCoverage(t, d, analyzer.CoverageSuccess, start)
	ddls = []activeDDL{waitingDDL(41)}
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertCoverage(t, d, analyzer.CoverageSuccess, start)
}

// A poll that could not read activity, analyse a running DDL or persist
// its finding is no evidence of safety.
func TestDetectorAttestsIncompletePollAsFailed(t *testing.T) {
	var ddls []activeDDL
	analysisErr := errors.New("advisor down")
	d := coverageDetector(&ddls, newMemorySink(), func() (*rca.Incident, error) {
		return nil, analysisErr
	})
	d.activity = func(context.Context) ([]activeDDL, error) {
		return nil, errors.New("connection refused")
	}
	start := time.Now()
	if _, err := d.PollOnce(context.Background()); err == nil {
		t.Fatal("activity error hidden")
	}
	assertCoverage(t, d, analyzer.CoverageFailed, start)
	d.activity = fixedActivity(&ddls)
	ddls = []activeDDL{waitingDDL(42)}
	for range 2 { // the failed analysis is not retried, but the DDL still runs
		if _, err := d.PollOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		assertCoverage(t, d, analyzer.CoverageFailed, start)
	}
	ddls = nil
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertCoverage(t, d, analyzer.CoverageSuccess, start)
}

func TestDetectorAttestsLostFindingAsFailed(t *testing.T) {
	ddls := []activeDDL{waitingDDL(43)}
	sink := &recordingFindingSink{err: errors.New("disk full")}
	d := coverageDetector(&ddls, sink, func() (*rca.Incident, error) {
		return warningIncident(), nil
	})
	start := time.Now()
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sink.inputs) != 1 {
		t.Fatalf("upserts = %d, want 1", len(sink.inputs))
	}
	assertCoverage(t, d, analyzer.CoverageFailed, start)
	sink.err = nil
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertCoverage(t, d, analyzer.CoverageSuccess, start)
}

// A detector that cannot write findings attests nothing.
func TestDetectorWithoutSinkAttestsNothing(t *testing.T) {
	var ddls []activeDDL
	d := coverageDetector(&ddls, nil, func() (*rca.Incident, error) { return nil, nil })
	if _, err := d.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertCoverage(t, d, "", time.Time{})
	var nilDetector *Detector
	if c := nilDetector.ReviewCoverage(); c.State != "" {
		t.Fatalf("nil detector attested %+v", c)
	}
}

// The analyzer reads the coverage while the poll goroutine writes it.
func TestDetectorCoverageConcurrentReads(t *testing.T) {
	var ddls []activeDDL
	d := coverageDetector(&ddls, newMemorySink(), func() (*rca.Incident, error) {
		return nil, nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			if _, err := d.PollOnce(context.Background()); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 50 {
		if s := d.ReviewCoverage().State; s != "" && s != analyzer.CoverageSuccess {
			t.Errorf("state %q during healthy polls", s)
		}
	}
	<-done
	assertCoverage(t, d, analyzer.CoverageSuccess, time.Time{})
}
