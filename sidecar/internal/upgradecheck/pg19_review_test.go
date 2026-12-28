package upgradecheck

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Brief composition is stateless. Check the persisted API contract as well
// as the content hash that decides whether a changed brief gets stored.
func reviewBrief(t *testing.T, c Check, provider string) (Brief, Check, string) {
	t.Helper()
	rep := Report{SourceMajor: 18, CheckedAt: at("2026-12-28"),
		Target: Target{Major: 19, Method: PGUpgrade, Provider: provider}, Checks: []Check{c}}
	b := newBrief(rep, briefFacts{}, BriefOptions{})
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var view struct {
		Settings     Check  `json:"settings"`
		Availability string `json:"target_availability"`
	}
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return b, view.Settings, view.Availability
}

func TestPG19ReviewStartupEvidenceInBrief(t *testing.T) {
	c := Check{ID: "U6", Status: Warn, Reason: "Copying the setting can prevent startup.",
		Total: 1, Rows: []Row{{"source": "configuration file", "object": "server",
			"name": "io_workers", "setting": "3", "change": "Remove the old setting."}}}
	b, got, _ := reviewBrief(t, c, "self-managed")
	clear, _, _ := reviewBrief(t, Check{ID: "U6", Status: Pass}, "self-managed")
	if got.Status != Warn || got.Reason != c.Reason || len(got.Rows) != 1 ||
		got.Rows[0]["name"] != "io_workers" || got.Rows[0]["change"] == "" ||
		b.Hash == clear.Hash || len(b.Blockers.Items) != 0 {
		t.Errorf("brief lost conditional startup evidence or made it a blocker: %+v", got)
	}
	if len(b.Checklist) == 0 || !strings.Contains(b.Checklist[0].Detail, "startup") {
		t.Errorf("preflight omits the startup risk: %+v", b.Checklist)
	}
}

func TestPG19ReviewStoredEvidenceChangesHash(t *testing.T) {
	c := Check{ID: "U6", Status: Block, Reason: "Remove escape_string_warning", Total: 1,
		Rows: []Row{{"source": "routine", "object": "public.f()", "name": "escape_string_warning",
			"change": "Reset this default."}}}
	b, got, _ := reviewBrief(t, c, "self-managed")
	c.Rows[0]["object"] = "public.g()"
	next, changed, _ := reviewBrief(t, c, "self-managed")
	if got.Status != Block || got.Total != 1 || len(got.Rows) != 1 ||
		got.Rows[0]["object"] != "public.f()" || got.Rows[0]["change"] == "" ||
		len(b.Blockers.Items) != 1 || b.Hash == next.Hash || len(changed.Rows) != 1 ||
		changed.Rows[0]["object"] != "public.g()" {
		t.Fatalf("stored defaults changed but history lost them: before=%+v after=%+v", got, changed)
	}
}

func TestPG19ReviewProviderCeiling(t *testing.T) {
	d := newDB(t, "")
	target := Target{Major: 19, Provider: "rds"}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{NewestOfferedMajor: 18})
	if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), "18") ||
		!strings.Contains(err.Error(), "19") || b.Hash != "" {
		t.Errorf("explicit request bypassed the PG18 offer cap: target=%d err=%v",
			b.Target.Major, err)
	}
	exploratory, _, availability := reviewBrief(t, Check{ID: "U6", Status: Pass}, "rds")
	if availability == "" || !strings.Contains(strings.ToLower(availability), "confirm") ||
		!strings.Contains(availability, "19") || exploratory.Target.Support.Status != "unknown" {
		t.Errorf("RDS offering inferred from community release: %+v %q",
			exploratory.Target, availability)
	}
	_, _, local := reviewBrief(t, Check{ID: "U6", Status: Pass}, "self-managed")
	if local != "" {
		t.Fatalf("self-managed target showed a hosted availability warning: %s", local)
	}
}

func TestPG19ReviewLogicalSlotPrerequisites(t *testing.T) {
	in := input{target: Target{Major: 19, Method: PGUpgrade}}
	for _, major := range []int{17, 18} {
		in.src.major = major
		status, reason := replicationVerdict(in, 1, 0)
		if status != Unknown || !strings.Contains(reason, "output_plugin_libraries") ||
			!strings.Contains(reason, "replica") || !strings.Contains(reason, "logical") {
			t.Errorf("PG%d unverified target: %s %s", major, status, reason)
		}
		for _, plugin := range []string{"test_decoding", "pgoutput", "my_plugin"} {
			row := Row{"kind": "slot", "slot": "cdc", "plugin": plugin}
			rep := Report{SourceMajor: major, Target: in.target, Checks: []Check{
				{ID: "U3", Status: Unknown, Reason: reason, Rows: []Row{row}, Total: 1}}}
			plan := slotSection(rep, BriefOptions{})
			if plan.State != SectionUnknown || plan.Total != 1 || len(plan.Items) != 1 ||
				plan.Items[0].Plugin != plugin || plan.Items[0].Name != "cdc" ||
				!strings.Contains(plan.Items[0].Step, "output_plugin_libraries") ||
				!strings.Contains(plan.Items[0].Step, "replica") {
				t.Errorf("PG%d slot %s: %+v", major, plugin, plan)
			}
		}
	}
	in.src.major = 16
	if status, _ := replicationVerdict(in, 1, 0); status != Block {
		t.Errorf("older source lost its blocker: %s", status)
	}
	in.src.major, in.target.Major = 17, 18
	if status, why := replicationVerdict(in, 1, 0); status != Pass ||
		!strings.Contains(why, "wal_level=logical") || strings.Contains(why, "output_plugin") {
		t.Errorf("PG17 to 18: %s %q", status, why)
	}
}
