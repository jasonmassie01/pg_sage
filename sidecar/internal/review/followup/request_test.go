package followup

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

const testQuery = "-9223372036854775808"

func request() Request {
	zone := time.FixedZone("India", 5*3600+1800)
	cut := time.Date(2026, 8, 23, 12, 17, 45, 123456000, zone)
	return Request{QueryID: testQuery, ActionID: math.MaxInt64, ExecutedAt: &cut,
		ActionOutcome: "success", StepState: "kept", Now: cut.Add(time.Hour)}
}

// This sentinel proves the preflight never opens a transaction. Database
// reads, including contention and denied permissions, use PostgreSQL below.
type noRead struct{}

func (noRead) Begin(context.Context) (pgx.Tx, error) {
	panic("unnecessary follow-up query")
}

func TestPendingAndIncompleteHaveNoRead(t *testing.T) {
	st := histstore.NewMonitored(noRead{})
	if r := Read(t.Context(), st, Request{}); r != nil {
		t.Fatalf("invented action %+v", r)
	}
	in := request()
	in.Now = in.ExecutedAt.Add(30*time.Minute - time.Nanosecond)
	r := Read(t.Context(), st, in)
	if r == nil || r.Problem != "" || r.QueryID != testQuery || r.ActionID != "9223372036854775807" ||
		r.Recovery != nil || r.Observation == nil || r.Observation.State != "waiting" ||
		r.Observation.Target != nil || r.Observation.Peers != nil ||
		!r.Observation.To.Equal(in.Now.Add(time.Nanosecond)) {
		t.Fatalf("unfinished watch %+v", r)
	}
	rb := in.ExecutedAt.Add(4 * time.Minute)
	in.ActionOutcome, in.StepState, in.RolledBackAt = "rolled_back", "reverted", &rb
	r = Read(t.Context(), st, in)
	if r.Problem != "" || r.Observation.State != "unavailable" || r.Observation.Target != nil ||
		r.Recovery == nil || r.Recovery.State != "waiting" || !r.Recovery.From.Equal(rb) ||
		!r.Recovery.To.Equal(rb.Add(30*time.Minute)) || r.Recovery.Target != nil {
		t.Fatalf("lost interruption %+v", r)
	}
}

func TestUnsupportedReceiptFailsBeforeReading(t *testing.T) {
	bad := []func(*Request){
		func(i *Request) { i.ActionID = -1 },
		func(i *Request) { i.QueryID = "0" },
		func(i *Request) { i.QueryID = "001" },
		func(i *Request) { i.QueryID = "1; PRIVATE" },
		func(i *Request) { i.QueryID = "9223372036854775808" },
		func(i *Request) { i.QueryID = "" },
		func(i *Request) { i.HistoryID = 71 },
		func(i *Request) { i.HistoryID = -1 },
		func(i *Request) { i.HistoryID = -2 },
		func(i *Request) { i.Now = time.Time{} },
		func(i *Request) { i.ExecutedAt = nil },
		func(i *Request) { *i.ExecutedAt = time.Time{} },
		func(i *Request) { *i.ExecutedAt = i.Now.Add(time.Nanosecond) },
		func(i *Request) { i.Now = i.ExecutedAt.Add(7*24*time.Hour - 30*time.Minute + time.Nanosecond) },
		func(i *Request) { i.StepState = "reverted" },
		func(i *Request) { i.StepState = "reverting" },
		func(i *Request) { i.StepState = "failed" },
		func(i *Request) { i.StepState = "pending" },
		func(i *Request) { i.StepState = "PRIVATE" },
		func(i *Request) { i.ActionOutcome = "PRIVATE" },
		func(i *Request) { i.ActionOutcome = "rolling_back" },
		func(i *Request) { i.ActionOutcome = "rollback_failed" },
		func(i *Request) { i.ActionOutcome = "partial" },
		func(i *Request) { i.ActionOutcome = "failed" },
		func(i *Request) { i.ActionOutcome = "rolled_back" },
		func(i *Request) { i.RolledBackAt = &i.Now },
		func(i *Request) { i.RolledBackAt = i.ExecutedAt; i.ActionOutcome = "reverted" },
		func(i *Request) { r := i.Now.Add(1); i.RolledBackAt = &r; i.ActionOutcome = "reverted" },
	}
	for n, mutate := range bad {
		in := request()
		mutate(&in)
		r := Read(t.Context(), histstore.NewMonitored(noRead{}), in)
		problem(t, n, r)
	}
}

func problem(t *testing.T, label int, r *Report) {
	t.Helper()
	if r == nil || r.Problem == "" || r.Observation != nil || r.Recovery != nil {
		t.Errorf("unsafe receipt %d %+v", label, r)
	}
	doc, err := json.Marshal(r)
	if err != nil || strings.Contains(string(doc), "PRIVATE") {
		t.Fatal("unsafe disclosure", err)
	}
}

func TestMissingStoreAndCancellation(t *testing.T) {
	in := request()
	problem(t, 1, Read(t.Context(), histstore.Store{}, in))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := Read(ctx, histstore.NewMonitored(noRead{}), in)
	problem(t, 2, r)
	if !strings.Contains(strings.ToLower(r.Problem), "cancel") {
		t.Fatalf("cancellation not distinguished %+v", r)
	}
}
