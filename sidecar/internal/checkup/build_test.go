package checkup

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backup"
)

func TestChecksSeparateStalenessFromWork(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	in := Input{Now: now, Backup: backup.State{State: "ok"}, Receipts: map[string]Receipt{}}
	names := map[string]bool{}
	for _, s := range Specs() {
		if names[s.ID] || s.Name == "" || s.Area == "" {
			t.Fatalf("invalid check %+v", s)
		}
		names[s.ID] = true
		in.Receipts[s.ID] = Receipt{State: "success", At: now, Expires: now.Add(time.Hour)}
	}
	if len(names) != 42 {
		t.Fatalf("%d checks", len(names))
	}
	r := Build(in)
	if r.OK != 42 || r.Unknown != 0 || r.ToFix != 0 {
		t.Fatalf("good coverage: %+v", r)
	}
	for _, a := range r.Areas {
		if a.State != "good" {
			t.Fatal(a)
		}
	}
	delete(in.Receipts, "backup_settings")
	if a := Build(in).Areas[0]; a.State != "good" || a.Checks[1].State != "cant_tell" {
		t.Fatal(a)
	}
	in.Backup = backup.State{State: "unknown"}
	if a := Build(in).Areas[0]; a.State != "cant_tell" {
		t.Fatal(a)
	}
	in.Receipts["disk_growth"] = Receipt{State: "success", At: now, Expires: now}
	if a := Build(in).Areas[1]; a.State != "cant_tell" {
		t.Fatal(a)
	}
	in.Issues = []Issue{{ID: "1", Category: "forecast_disk_growth", Title: "Disk filling"},
		{ID: "2", Category: "invalid_index", Title: "Index broken"},
		{ID: "3", Category: "upgrade_readiness", Title: "Version note", Note: true}}
	r = Build(in)
	if r.Areas[1].State != "to_fix" || r.Areas[4].State != "to_fix" ||
		r.Areas[5].State != "good" || r.ToFix != 2 {
		t.Fatalf("wrong precedence: %+v", r)
	}
	in.Issues = nil
	if a := Build(in).Areas[4]; a.State != "good" {
		t.Fatalf("closed issue retained: %+v", a)
	}
}

func TestNoDataCannotEarnGood(t *testing.T) {
	t.Parallel()
	for _, in := range []Input{{}, {Offline: true, Backup: backup.State{State: "ok"}}} {
		r := Build(in)
		if len(r.Areas) != 6 || r.Unknown != 42 || r.OK != 0 {
			t.Fatalf("empty coverage: %+v", r)
		}
		for _, area := range r.Areas {
			if area.State != "cant_tell" {
				t.Errorf("missing area passed: %s", area.ID)
			}
			for _, c := range area.Checks {
				if c.Text == "" || c.Fix == "" {
					t.Fatalf("no way forward for %s", c.ID)
				}
			}
		}
	}
}

func TestUnsupportedAndLatestCoverage(t *testing.T) {
	now := time.Now()
	receipts := map[string]Receipt{"backup_settings": {State: "not_possible_here", At: now,
		Expires: now.Add(time.Minute)}}
	r := Build(Input{Now: now, Receipts: receipts})
	if r.Areas[0].Checks[1].State != "not_needed" || r.Unknown != 41 {
		t.Fatalf("%+v", r.Areas[0])
	}
	receipts["backup_settings"] = Receipt{State: "success", At: now.Add(time.Second),
		Expires: now.Add(time.Hour)}
	if got := Build(Input{Now: now, Receipts: receipts}); got.Unknown != 42 {
		t.Fatal("future receipt accepted")
	}
}

// Pure input transformation. Another goroutine cannot change these private receipts.
func TestPartialIssueReadNeverDeclaresARepair(t *testing.T) {
	t.Parallel()
	now := time.Now()
	in := Input{Now: now, Incomplete: true, Backup: backup.State{State: "ok"},
		Receipts: map[string]Receipt{}, Issues: []Issue{
			{ID: "f1", Category: "invalid_index", Title: "Rebuild index"},
		}}
	for _, s := range Specs() {
		in.Receipts[s.ID] = Receipt{State: "success", At: now, Expires: now.Add(time.Hour)}
	}
	report := Build(in)
	if report.ToFix != 1 || report.OK != 0 || report.Unknown < 41 {
		t.Fatalf("incomplete read treated as clean or hiding issue: %+v", report)
	}
	for _, area := range report.Areas {
		if area.State == "good" {
			t.Fatal(area)
		}
	}
	if d, err := Since(t.Context(), nil, "shop", in); d != nil || err != nil {
		t.Fatalf("partial list reported changes: %v %v", d, err)
	}
	in.Incomplete = false
	if full := Build(in); full.OK == 0 || full.ToFix != 1 {
		t.Fatal(full)
	}
}
