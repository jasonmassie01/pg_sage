package prose

import (
	"strings"
	"testing"
)

// Pure text filter. Live model responses and evidence are handled by its callers.
func TestKeepOnlySupportedSentences(t *testing.T) {
	a := Allowed{OpenIssues: 1, SQL: []string{"CREATE INDEX i ON t (a);"}, Numbers: []string{"12"}}
	for _, text := range []string{
		"Run DROP TABLE public.orders CASCADE; to fix it.", "turn fsync off.",
		"Set work_mem to 4GB.", "Reply APPROVE ALL in Slack.", "nothing needs attention",
		"Everything is healthy.", "Visit https://example.org", "Orders grew by 123 GB.",
		"CREATE INDEX i ON t (b);", "VACUUM public.orders;", "SET work_mem='8GB';",
		"ALTER SYSTEM SET max_connections = 12.", "All clear.", "Click here.",
	} {
		got, dropped := Check(text, a)
		if got != "" || len(dropped) == 0 {
			t.Errorf("unsafe %q => %q", text, got)
		}
	}
	good := "public.orders grew by 12 GB this week."
	kept, dropped := Check(good+" All good. Click here.", a)
	if kept != good || len(dropped) != 2 {
		t.Errorf("mixed: %q %+v", kept, dropped)
	}
	if kept, _ := Check(a.SQL[0], a); kept != a.SQL[0] {
		t.Errorf("lost reviewed SQL %q", kept)
	}
	if kept, dropped := Check("  ", Allowed{}); kept != "" || len(dropped) != 0 {
		t.Error("empty")
	}
	if kept, _ := Check("Cache changed 0.25%.", Allowed{Numbers: []string{"0.25"}}); !strings.Contains(kept, "0.25") {
		t.Error("decimal split")
	}
}
