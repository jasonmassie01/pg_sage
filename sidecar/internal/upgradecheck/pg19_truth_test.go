package upgradecheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// All seven checks are present. Only the selected one varies. Pure tests,
// with real catalog, permission and persistence controls in pg19_truth_db_test.
func truthReport(c Check, method string) Report {
	rep := pg14Report("self-managed")
	rep.SourceMajor, rep.SourceVersionNum = 18, 180007
	rep.Target.Major, rep.Target.Method = 19, method
	for i, old := range rep.Checks {
		rep.Checks[i] = Check{ID: old.ID, Status: Pass, Rows: []Row{}}
		if c.ID == old.ID {
			rep.Checks[i] = c
		}
	}
	return rep
}

func requireHonestBrief(t *testing.T, b Brief, confirmed int) {
	t.Helper()
	doc, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var view Brief
	if err := json.Unmarshal(doc, &view); err != nil {
		t.Fatal(err)
	}
	if view.Blockers.State != SectionUnknown || len(view.Blockers.Items) != confirmed ||
		len(view.Blockers.Unknown) == 0 || strings.Contains(strings.ToLower(string(doc)),
		NoBlockersFound) || !strings.Contains(strings.ToLower(view.Blockers.Summary),
		"incomplete") || len(view.Checklist) != 7 ||
		!strings.Contains(strings.ToLower(view.Checklist[0].Detail), "incomplete") {
		t.Errorf("incomplete evidence presented as certain: %+v first=%+v",
			view.Blockers, stepIndex(t, view, "resolve_blockers"))
	}
}

func TestPG19TruthSerializedSummary(t *testing.T) {
	t.Parallel()
	for _, c := range []Check{
		{ID: "U6", Status: Unknown, SQLState: "42501", Reason: "Check startup settings."},
		{ID: "U3", Status: Unknown, Reason: "Check target capacity.", Total: 1,
			Rows: []Row{{"kind": "slot", "slot": "cdc", "plugin": "pgoutput"}}},
		{ID: "U6", Status: Warn, Incomplete: true, Reason: "Review the transferred settings."},
		{ID: "U6", Status: Block, Incomplete: true, Reason: "Fix the known restore blocker.", Total: 1},
	} {
		want := 0
		if c.Status == Block {
			want = 1
		}
		b := newBrief(truthReport(c, PGUpgrade), briefFacts{}, BriefOptions{})
		requireHonestBrief(t, b, want)
	}
	b := newBrief(truthReport(Check{}, PGUpgrade), briefFacts{}, BriefOptions{})
	if b.Blockers.State != SectionKnown || b.Blockers.Summary != NoBlockersFound ||
		len(b.Blockers.Unknown) != 0 || !strings.Contains(b.Checklist[0].Detail, NoBlockersFound) {
		t.Fatalf("a completely observed clean fixture is still clean: %+v", b.Blockers)
	}
}

func subscriptionBrief(t *testing.T, method, enabled string) Brief {
	t.Helper()
	c := Check{ID: "U3", Status: Unknown, Reason: "Check origin capacity.", Total: 1,
		Rows: []Row{{"kind": "subscription", "subscription": "local_sub", "enabled": enabled}}}
	return newBrief(truthReport(c, method), briefFacts{}, BriefOptions{})
}

func TestPG19TruthSubscriptionState(t *testing.T) {
	t.Parallel()
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		off := subscriptionBrief(t, method, "false")
		on := subscriptionBrief(t, method, "true")
		if off.Hash == on.Hash || off.Hash == "" {
			t.Errorf("%s state change lost in hash", method)
		}
		checkSubscriberStep(t, off, false)
		checkSubscriberStep(t, on, true)
	}
}

func checkSubscriberStep(t *testing.T, b Brief, enabled bool) {
	t.Helper()
	doc, err := json.Marshal(b.SlotPlan)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Items []struct {
			Enabled *bool `json:"enabled"`
		}
	}
	if err := json.Unmarshal(doc, &plan); err != nil || len(plan.Items) != 1 ||
		plan.Items[0].Enabled == nil || *plan.Items[0].Enabled != enabled {
		t.Errorf("enabled=%t was not retained: %s err=%v", enabled, doc, err)
	}
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	detail := strings.ToLower(stepIndex(t, b, "slot_plan").Detail)
	if !strings.Contains(detail, state) || !strings.Contains(detail, "local_sub") ||
		strings.Contains(detail, "repoint") || (!enabled && strings.Contains(detail, "resume")) ||
		(b.Method != PGUpgrade && !strings.Contains(detail, "publisher")) {
		t.Errorf("%s %s: %s", b.Method, state, detail)
	}
}

// Probe the legacy PG16-to-17 boundary without requiring every lab to
// initialize two distinct servers with opposite checksum defaults.
type checksumFixture struct {
	pgx.Tx
	value string
}

func (q checksumFixture) QueryRow(context.Context, string, ...any) pgx.Row { return q }
func (q checksumFixture) Scan(v ...any) error {
	*v[0].(*string) = q.value
	return nil
}

func TestPG19TruthChecksumDefaults(t *testing.T) {
	t.Parallel()
	in := input{src: source{major: 16}}
	for _, tc := range []struct {
		value  string
		major  int
		method string
		want   Status
		advice string
	}{
		{"on", 17, PGUpgrade, Block, "--data-checksums"},
		{"on", 17, BlueGreen, Warn, "--data-checksums"},
		{"off", 17, PGUpgrade, Pass, "off"},
		{"on", 18, PGUpgrade, Pass, "on"},
		{"off", 19, PGUpgrade, Block, "--no-data-checksums"},
	} {
		in.target = Target{Major: tc.major, Method: tc.method}
		got, err := checkChecksums(t.Context(), checksumFixture{value: tc.value}, in)
		if err != nil || got.Status != tc.want || !strings.Contains(got.Reason, tc.advice) ||
			len(got.Rows) != 1 || got.Rows[0]["data_checksums"] != tc.value {
			t.Errorf("%+v: got %+v err=%v", tc, got, err)
		}
	}
}
