package pgconf

import (
	"strings"
	"testing"
)

// Read-only metadata, with no state transitions or error-returning operations.
// The advisor, packet and collection suites exercise its production consumers.
var pg19AdviceNames = []string{"io_min_workers", "io_max_workers",
	"log_autovacuum_min_duration", "log_autoanalyze_min_duration"}

func TestPG19SettingsAdviceLimits(t *testing.T) {
	for _, name := range pg19AdviceNames {
		doc, ok := AdviceOnlyDocs[name]
		if !ok || doc.Description == "" || doc.Guidance == "" || RequiresRestart(name) {
			t.Errorf("missing or invalid reloadable advice for %s: %+v", name, doc)
		}
		if AdvisorGUC(name) || ExecutableGUC(name) || AutonomousGUC(name) {
			t.Errorf("unexpected write permission for %s", name)
		}
		notes := strings.Join(doc.NotesFor(19), " ")
		if len(doc.NotesFor(0)) > 0 || notes == "" {
			t.Errorf("version evidence missing for %s: %q", name, notes)
		}
		if strings.HasPrefix(name, "io_") {
			if doc.SafeMin != 1 || doc.SafeMax != 32 || doc.Unit != "count" ||
				!strings.Contains(notes, "io_method = worker") {
				t.Errorf("wrong worker bounds or mode for %s: %+v", name, doc)
			}
		} else if doc.SafeMin != -1 || doc.SafeMax != 2147483647 ||
			doc.Unit != "ms" || doc.BaseUnit != "ms" || !strings.Contains(notes, "-1") ||
			!strings.Contains(notes, "0") {
			t.Errorf("wrong duration bounds or special values for %s: %+v", name, doc)
		}
		if name != "log_autovacuum_min_duration" && len(doc.NotesFor(18)) != 0 {
			t.Errorf("%s leaked onto PG18", name)
		}
	}
}

func TestPG19SettingsNotes(t *testing.T) {
	if notes := AdviceOnlyDocs["io_workers"].NotesFor(19); len(notes) != 0 {
		t.Errorf("retired io_workers advice on PG19: %v", notes)
	}
	text := strings.Join(AdviceOnlyDocs["io_method"].NotesFor(19), " ")
	for _, term := range []string{"io_min_workers", "io_max_workers", "restart", "io_uring"} {
		if !strings.Contains(text, term) || strings.Contains(text, "io_workers") {
			t.Errorf("PG19 io_method note %q needs %q without the old name", text, term)
		}
	}
	doc := AdviceOnlyDocs["log_autovacuum_min_duration"]
	for _, major := range []int{14, 17, 18} {
		note := strings.ToLower(strings.Join(doc.NotesFor(major), " "))
		if !strings.Contains(note, "analyze") || strings.Contains(note, "log_autoanalyze_") {
			t.Errorf("PG%d must describe the common logging threshold: %q", major, note)
		}
	}
	if !strings.Contains(strings.Join(doc.NotesFor(19), " "), "log_autoanalyze_min_duration") {
		t.Error("PG19 needs independent analyze logging advice")
	}
}
