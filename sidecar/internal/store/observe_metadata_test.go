package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func observationFixture(t *testing.T) (*pgxpool.Pool, *DatabaseStore, int) {
	t.Helper()
	db := newLifecyclePool(t)
	ds := lifecycleDatabases(t, db)
	id, err := ds.CreateObserveOnly(t.Context(), validInput(), 1)
	if err != nil || id <= 0 {
		t.Fatalf("create observation registration %d: %v", id, err)
	}
	return db, ds, id
}

func readObservation(t *testing.T, pool *pgxpool.Pool, id int) ObserveMember {
	t.Helper()
	got, err := NewDiscoveryStore(pool).ObserveMembers(t.Context(), int64(id), time.Now())
	if err != nil || len(got) != 1 || got[0].ID != int64(id) {
		t.Fatalf("read registration %d: %+v, %v", id, got, err)
	}
	return got[0]
}

func addSweep(t *testing.T, ds *DatabaseStore, id int, at time.Time, status, payload string) {
	t.Helper()
	if err := ds.RecordObserveSweep(t.Context(), ObserveSweep{DatabaseID: id, Status: status,
		RoundID: 1, SweptAt: at, Grade: json.RawMessage(payload), Error: "PRIVATE ERROR"}); err != nil {
		t.Fatalf("record sweep of registration %d: %v", id, err)
	}
}

func TestObserveMetadataPreservesEvidenceWithoutClaimingCurrentCoverage(t *testing.T) {
	p, ds, id := observationFixture(t)
	at := time.Now().UTC().Truncate(time.Microsecond)
	addSweep(t, ds, id, at, ObserveOK, `{"exposure_findings":3,
		"exposure_total":7,"exposure_complete":7,"private":"SECRET"}`)
	for i, fail := range []struct{ state, payload string }{
		{ObserveUnreachable, ""},
		{ObserveFailed, `{"exposure_findings":0}`},
		{ObserveOK, `{"exposure_findings":"0"}`},
		{ObserveOK, `{"exposure_findings":0,"exposure_total":7,"exposure_complete":4}`},
		{ObserveUnreachable, ""},
	} {
		now := at.Add(time.Duration(i+1) * time.Second)
		addSweep(t, ds, id, now, fail.state, fail.payload)
		r := readObservation(t, p, id)
		if r.SweepStatus != fail.state || r.SweptAt == nil || !r.SweptAt.Equal(now) ||
			r.LastCount == nil || *r.LastCount != 3 || r.LastAt == nil || !r.LastAt.Equal(at) ||
			(fail.state != ObserveOK && r.Count != nil) {
			t.Fatalf("lost prior evidence or credited an outage: %+v", r)
		}
	}
	t2 := at.Add(time.Minute)
	addSweep(t, ds, id, t2, ObserveOK,
		`{"exposure_findings":0,"exposure_total":7,"exposure_complete":7}`)
	addSweep(t, ds, id, t2.Add(time.Second), ObserveFailed, "")
	r := readObservation(t, p, id)
	if r.LastCount == nil || *r.LastCount != 0 || !r.LastAt.Equal(t2) || r.Count != nil {
		t.Fatalf("old exposure survived a complete clean check: %+v", r)
	}
}

func TestObserveMetadataLateWriterAndTargetReplacement(t *testing.T) {
	p, ds, id := observationFixture(t)
	at := time.Now().UTC().Truncate(time.Microsecond)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- ds.RecordObserveSweep(t.Context(), ObserveSweep{DatabaseID: id,
				Status: ObserveOK, RoundID: int64(i), SweptAt: at.Add(time.Duration(i) * time.Second),
				Grade: json.RawMessage(`{"exposure_findings":` + strconv.Itoa(i) + `}`)})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	r := readObservation(t, p, id)
	if r.Count == nil || *r.Count != 8 || !r.IdentityOK {
		t.Fatalf("older write superseded a later sweep: %+v", r)
	}
	old := validInput()
	if _, err := p.Exec(t.Context(), `UPDATE sage.databases SET host='replacement' WHERE id=$1`,
		id); err != nil {
		t.Fatal(err)
	}
	err := ds.RecordObserveSweep(t.Context(), ObserveSweep{DatabaseID: id, Status: ObserveOK,
		RoundID: 10, SweptAt: at.Add(time.Minute), Grade: json.RawMessage(`{"exposure_findings":0}`),
		Target: &ObserveTarget{Host: old.Host, Port: old.Port, Database: old.DatabaseName}})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("late write against a replaced target: %v", err)
	}
	if r = readObservation(t, p, id); r.IdentityOK {
		t.Fatalf("unrelated target inherited a sweep: %+v", r)
	}
	addSweep(t, ds, id, at.Add(2*time.Minute), ObserveFailed, "")
	if r = readObservation(t, p, id); !r.IdentityOK || r.LastCount != nil {
		t.Fatalf("new target inherited the prior exposure: %+v", r)
	}
}

func TestObserveMetadataInvalidMissingAndCanceled(t *testing.T) {
	p, _, id := observationFixture(t)
	d := NewDiscoveryStore(p)
	for _, n := range []int64{-1, 1 << 40} {
		if _, err := d.ObserveMembers(t.Context(), n, time.Now()); !errors.Is(err, ErrValidation) {
			t.Fatalf("bad ID %d: %v", n, err)
		}
	}
	if rows, err := d.ObserveMembers(t.Context(), int64(id)+1, time.Now()); err != nil ||
		len(rows) != 0 {
		t.Fatalf("unknown registration: %+v, %v", rows, err)
	}
	if _, err := NewDiscoveryStore(nil).ObserveMembers(t.Context(), 0, time.Now()); err == nil {
		t.Fatal("missing meta store looked healthy")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ObserveMembers(ctx, 0, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}
