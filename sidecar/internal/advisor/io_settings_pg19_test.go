package advisor

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Tests use one advisor per case. Its single review loop is sequential.
// Missing, stale or malformed evidence must never close a live conflict.
func workerSettings19(low, high string) *collector.Snapshot {
	return &collector.Snapshot{ConfigData: ioSnap(
		collector.PGSetting{Name: "server_version_num", Setting: "190002", Context: "internal",
			Source: "default"},
		collector.PGSetting{Name: "io_method", Setting: "worker", Context: "postmaster",
			Source: "default"},
		collector.PGSetting{Name: "io_min_workers", Setting: low, Context: "sighup",
			Source: "configuration file"},
		collector.PGSetting{Name: "io_max_workers", Setting: high, Context: "sighup",
			Source: "default"},
		ioSetting("effective_io_concurrency", "16", "default"),
		ioSetting("maintenance_io_concurrency", "16", "default"))}
}

func TestPG19SettingsWorkerConflict(t *testing.T) {
	a := newTestAdvisor(true, false, 0)
	a.WithPGVersion(190002)
	snap := workerSettings19("9", "8")
	got := ioFindings(a.analyzeSnapshot(context.Background(), snap))
	if len(got) != 1 || !slices.Contains(a.LastEvaluatedCategories(), "io_settings") {
		t.Fatalf("unreachable worker minimum: findings %+v", got)
	}
	f := got[0]
	if f.Severity != "info" || f.ObjectIdentifier != "instance:io_min_workers" ||
		f.Detail["value"] != "9" || f.Detail["io_max_workers"] != "8" ||
		f.Detail["source"] != "configuration file" || f.Detail["max_source"] != "default" ||
		f.Detail["pg_major"] != 19 || f.RecommendedSQL != "" || f.RollbackSQL != "" {
		t.Errorf("expected read-only evidence for both limits: %+v", f)
	}
	text := f.Title + " " + f.Recommendation
	for _, term := range []string{"io_min_workers", "io_max_workers", "reload", "provider",
		"configuration file", "9", "8"} {
		if !strings.Contains(text, term) || strings.Contains(text, "io_workers") {
			t.Errorf("PG19 conflict missing %q or using retired name: %s", term, text)
		}
	}
	a.WithInstanceOwner(func() (string, bool) { return "other", false })
	if fs, ok := a.ioSettingsCycle(snap, a.ownership()); !ok || len(fs) != 0 {
		t.Errorf("fleet duplicate: %+v, evaluated %t", fs, ok)
	}
	a.WithInstanceOwner(func() (string, bool) { return "self", true })
	snap.ConfigData.PGSettings[2].Setting = "8"
	if fs, ok := a.ioSettingsCycle(snap, a.ownership()); !ok || len(fs) != 0 {
		t.Errorf("equal worker limits must clear the conflict: %+v, evaluated %t", fs, ok)
	}
}

func TestPG19SettingsWorkerEvidence(t *testing.T) {
	a := newTestAdvisor(true, false, 0)
	a.WithPGVersion(190000)
	for _, tc := range []struct {
		low, high string
		evaluated bool
		count     int
	}{
		{"1", "32", true, 0}, {"32", "1", true, 1}, {"2", "8", true, 0},
		{"0", "1", false, 0}, {"33", "1", false, 0}, {"2", "0", false, 0},
		{"x", "1", false, 0}, {"", "1", false, 0}, {"9", "33", false, 0},
	} {
		snap := workerSettings19(tc.low, tc.high)
		fs, ok := a.ioSettingsCycle(snap, a.ownership())
		if len(fs) != tc.count || ok != tc.evaluated {
			t.Errorf("limits %+v: findings %+v, evaluated %t", tc, fs, ok)
		}
	}
	snap := workerSettings19("2", "1")
	rows := snap.ConfigData.PGSettings
	rows[2].Source, rows[3].Source = "default", "command line"
	fs, ok := a.ioSettingsCycle(snap, a.ownership())
	if !ok || len(fs) != 1 || !strings.Contains(fs[0].Recommendation, "command line") {
		t.Fatalf("cap below default minimum: %+v, evaluated %t", fs, ok)
	}
}

func TestPG19SettingsStaleWorkers(t *testing.T) {
	a := newTestAdvisor(true, false, 0)
	a.WithPGVersion(190000)
	for name, change := range map[string]func(*collector.Snapshot, []collector.PGSetting){
		"partial": func(s *collector.Snapshot, r []collector.PGSetting) {
			s.ConfigData.PGSettings = r[:3]
		},
		"failed": func(s *collector.Snapshot, r []collector.PGSetting) {
			s.Unavailable = map[string]string{"config_data": "read failed"}
		},
		"stale":     func(_ *collector.Snapshot, r []collector.PGSetting) { r[0].Setting = "180000" },
		"pending":   func(_ *collector.Snapshot, r []collector.PGSetting) { r[1].PendingRestart = true },
		"no source": func(_ *collector.Snapshot, r []collector.PGSetting) { r[2].Source = "" },
		"bad unit":  func(_ *collector.Snapshot, r []collector.PGSetting) { r[3].Unit = "kB" },
		"unknown":   func(_ *collector.Snapshot, r []collector.PGSetting) { r[1].Setting = "?" },
		"duplicate": func(s *collector.Snapshot, r []collector.PGSetting) {
			s.ConfigData.PGSettings = append(r, r[2])
		},
	} {
		snap := workerSettings19("9", "8")
		change(snap, snap.ConfigData.PGSettings)
		if fs, ok := a.ioSettingsCycle(snap, a.ownership()); ok || len(fs) != 0 {
			t.Errorf("%s: %+v, evaluated %t, want incomplete evidence", name, fs, ok)
		}
	}
}

func TestPG19SettingsSyncNote(t *testing.T) {
	for _, method := range []string{"sync", "io_uring"} {
		snap := workerSettings19("9", "8")
		row := &snap.ConfigData.PGSettings[1]
		row.Setting, row.Source = method, "configuration file"
		fs := ioSettingsFindings(snap.ConfigData, 19)
		if method == "io_uring" {
			if len(fs) != 0 {
				t.Errorf("worker bounds are inactive on io_uring: %+v", fs)
			}
			continue
		}
		if len(fs) != 1 || fs[0].ObjectIdentifier != "instance:io_method" {
			t.Fatalf("sync must report only the method: %+v", fs)
		}
		note, _ := fs[0].Detail["doc_note"].(string)
		if strings.Contains(note, "io_workers") || !strings.Contains(note, "io_min_workers") ||
			!strings.Contains(note, "io_max_workers") || !strings.Contains(note, "restart") {
			t.Errorf("PG19 method note uses wrong controls: %q", note)
		}
	}
}
