package notify

import (
	"strings"
	"testing"
)

// This formatter does no I/O. The RCA ticker tests cover repeated observations,
// persistence and failure. Run cases concurrently to catch shared event state.
func TestOnCallGuidance(t *testing.T) {
	for _, tc := range []struct{ signal, impact, next, avoid string }{
		{"lock_contention", "time out", "blocking transaction", "cancel"},
		{"connections_high", "new sessions", "pool", "restart"},
		{"log_connection_refused", "new sessions", "pool", "restart"},
		{"log_disk_full", "writes", "filesystem", "delete"},
		{"disk_almost_full", "writes", "free space", "disk is full"},
		{"long_query", "session", "wait", "finished"},
		{"log_slow_query", "finished", "plan", "still running"},
		{"log_statement_timeout", "stopped", "wait", "still running"},
		{"slot_stalled", "WAL", "consumer", "drop"},
		{"log_replication_slot_inactive", "resume", "resync", "drop"},
	} {
		t.Run(tc.signal, func(t *testing.T) {
			t.Parallel()
			in := sampleIncident()
			in.RootCause, in.SignalIDs = "Measured cause", []string{tc.signal}
			resolved := IncidentResolvedEvent(in)
			if strings.Contains(resolved.Body, tc.next) || !resolved.Resolve {
				t.Fatalf("stale action in recovery: %s", resolved.Body)
			}
			for _, ev := range []Event{IncidentDetectedEvent(in), IncidentEscalatedEvent(in)} {
				if !strings.Contains(ev.Body, tc.impact) || !strings.Contains(ev.Body, tc.next) ||
					!strings.Contains(ev.Body, in.RootCause) || strings.Contains(ev.Body, tc.avoid) ||
					ev.DedupKey == "" || ev.DedupKey != resolved.DedupKey || ev.Resolve {
					t.Fatalf("incorrect opening guidance or identity: %s", ev.Body)
				}
			}
		})
	}
}

func TestOnCallGuidanceScope(t *testing.T) {
	t.Parallel()
	in := sampleIncident()
	in.RootCause = "Capacity"
	for _, ids := range [][]string{nil, {}, {""}, {"log_disk_full_extra"}, {"unknown"}} {
		in.SignalIDs = ids
		got := IncidentDetectedEvent(in)
		if !strings.Contains(got.Body, "Capacity") || strings.Contains(got.Body, "Check ") {
			t.Errorf("invented advice on %q: %s", ids, got.Body)
		}
	}
	for _, ids := range [][]string{{"connections_high", "lock_contention"},
		{"lock_contention", "connections_high", "lock_contention"}} {
		in.SignalIDs = ids
		body := IncidentDetectedEvent(in).Body
		if strings.Count(body, "blocking transaction") != 1 || strings.Contains(body, "pool") {
			t.Fatalf("competing actions for one lock pile-up: %s", body)
		}
	}
}
