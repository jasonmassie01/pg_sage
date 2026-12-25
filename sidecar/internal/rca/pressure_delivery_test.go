package rca

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

type pressureRecorder struct {
	EventDispatcher
	calls []notify.Event
}

func (r *pressureRecorder) QueueEmergency(ev notify.Event) bool {
	r.calls = append(r.calls, ev)
	return true
}

func TestPressureUsesOriginalIncidentForEmergencyDelivery(t *testing.T) {
	e := testEngine()
	e.WithDatabaseName("shop")
	sink := new(pressureRecorder)
	e.WithDispatcher(sink)
	m := MeasuredProblem{At: time.Now(), Signal: "disk_almost_full", Subject: "writes",
		Active: true, Known: true, Title: "The disk is full."}
	e.observeMeasured(m)
	e.queuePressure(m)
	inc := e.ActiveIncidents()[0]
	want := notify.IncidentResolvedEvent(incidentInfo(&inc)).DedupKey
	if len(sink.calls) != 1 || sink.calls[0].DedupKey != want || want == "" {
		t.Fatalf("changed identity: %+v", sink.calls)
	}
	e.trackFor(inc.ID).persisted = true
	e.queuePressure(m)
	if len(sink.calls) != 1 {
		t.Fatal("duplicate durable alert")
	}
	if err := e.RecordMeasured(context.Background(), nil, m); err != nil || len(sink.calls) != 1 {
		t.Fatal("poolless watcher published")
	}
}
