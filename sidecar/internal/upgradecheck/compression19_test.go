package upgradecheck

import (
	"encoding/json"
	"strings"
	"testing"
)

// The isolated copy trials measure actual codecs and bytes. Here the brief,
// copy inventory and fallback steps must agree on what the operator checks.
func TestCompressionRehearsal19(t *testing.T) {
	t.Parallel()
	checks := rehearsalChecks19()
	if len(checks) != 3 {
		t.Fatalf("expected JIT, compression and vacuum guidance, got %v", checks)
	}
	topic := checks[1]
	for _, phrase := range []string{
		"pg_column_compression", "old values", "INSERT ... SELECT", "regenerated values",
		"can retain", "Small values", "uncompressed", "column overrides",
		"default_toast_compression", "lz4 when available", "otherwise pglz",
	} {
		if strings.Count(topic, phrase) != 1 {
			t.Errorf("expected one %q in %q", phrase, topic)
		}
	}
	if strings.Contains(topic, "new values use") {
		t.Error("a new row may reuse the original compressed input")
	}
	for major := 14; major <= 18; major++ {
		report := actionScopeReport(major, 19, PGUpgrade, "c")
		brief := newBrief(report, briefFacts{}, BriefOptions{})
		step := stepIndex(t, brief, "rehearsal")
		if step.Owner != "operator" || strings.Count(step.Detail, topic) != 1 ||
			step.Order >= stepIndex(t, brief, "cutover").Order || brief.Hash == "" {
			t.Errorf("PG%d lacks operator check before cutover: %+v", major, step)
		}
		brief.Checklist[step.Order-1].Detail = strings.Replace(step.Detail, topic, "", 1)
		if briefHash(brief) == brief.Hash {
			t.Errorf("PG%d dropped rehearsal detail from history", major)
		}
	}
}

func TestCompressionRunbook19(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	if !r.Complete || r.Status != Pass || len(r.Local.RehearsalChecks) != 3 {
		t.Fatalf("expected complete runbook, got %s", r.Status)
	}
	topic := r.Local.RehearsalChecks[1]
	joined := strings.Join(r.Steps, "\n")
	work := strings.Index(joined, "pg_upgrade --copy")
	advice := strings.Index(joined, topic)
	fallback := strings.Index(joined, "Test fallback before writes")
	if strings.Count(joined, topic) != 1 || !strings.Contains(topic, "pg_column_compression") ||
		work < 0 || advice <= work || fallback <= advice {
		t.Errorf("compression guidance misplaced or incomplete: %s", joined)
	}
	data, err := json.Marshal(r.Local)
	if err != nil || strings.Count(string(data), topic) != 1 {
		t.Errorf("inventory JSON must include the exact same instruction once: %v", err)
	}
}

func TestCompressionRehearsalControls(t *testing.T) {
	t.Parallel()
	for _, b := range []Brief{
		{},
		{Method: Logical, Source: BriefVersion{Major: 18}, Target: BriefVersion{Major: 19}},
		{Method: BlueGreen, Source: BriefVersion{Major: 17}, Target: BriefVersion{Major: 19}},
		{Method: PGUpgrade, Source: BriefVersion{Major: 13}, Target: BriefVersion{Major: 19}},
		{Method: PGUpgrade, Source: BriefVersion{Major: 14}, Target: BriefVersion{Major: 18}},
		{Method: PGUpgrade, Source: BriefVersion{Major: 19}, Target: BriefVersion{Major: 19}},
		{Method: PGUpgrade, Source: BriefVersion{Major: 18}, Target: BriefVersion{Major: 20}},
	} {
		const old = "Upgrade the copy, refresh its statistics, and compare your ten most used queries."
		if detail := rehearsalDetail(b); detail != old {
			t.Errorf("unexpected advice from %d to %d via %s: %q",
				b.Source.Major, b.Target.Major, b.Method, detail)
		}
	}
}
