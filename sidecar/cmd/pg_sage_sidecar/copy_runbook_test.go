package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// These tests use in-memory writers. The physical rehearsal tests real
// socket reads, the native executable and data checksums separately.
func TestUpgradeCopyRunbookHelp(t *testing.T) {
	var b bytes.Buffer
	if got := copyHelp(&b); got != 0 || !strings.Contains(b.String(), "--runbook") ||
		!strings.Contains(b.String(), "start") || !strings.Contains(b.String(), "review") {
		t.Fatalf("help exit %d: %s", got, b.String())
	}
	for _, args := range [][]string{{"--runbook"}, {"--runbook", "--database", ""},
		{"--runbook", "--stable-copy", "--source-major", "19"}, {"--runbook=invalid"}} {
		var out, diag bytes.Buffer
		if got := runCopy(args, &out, &diag); got != 64 || out.Len() != 0 ||
			!strings.Contains(diag.String(), "upgrade-copy") {
			t.Fatalf("invalid arguments %v exit %d output %q %q", args, got, &out, &diag)
		}
	}
}

func TestUpgradeCopyRunbookWriter(t *testing.T) {
	for _, tc := range []struct {
		status   upgradecheck.Status
		complete bool
		want     int
	}{
		{upgradecheck.Pass, true, 0}, {upgradecheck.Pass, false, 2},
		{upgradecheck.Warn, true, 2}, {upgradecheck.Unknown, false, 2},
		{upgradecheck.Block, true, 1}, {upgradecheck.Block, false, 2}, {"", true, 2},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			t.Parallel()
			r := runbookOutputSample()
			r.Status, r.Complete = tc.status, tc.complete
			var out bytes.Buffer
			if code := writeRunbook(&out, r, true); code != tc.want {
				t.Fatalf("JSON exit %d, want %d", code, tc.want)
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(out.Bytes(), &m); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			for _, key := range []string{"local", "shared", "text", "steps", "status",
				"complete", "summary", "scope", "scan_ms"} {
				if len(m[key]) == 0 || string(m[key]) == "null" {
					t.Errorf("missing runbook field %s", key)
				}
			}
			checkRunbookText(t, r, tc.want)
			for _, asJSON := range []bool{true, false} {
				if code := writeRunbook(copyOutputFailure{}, r, asJSON); code != 74 {
					t.Fatalf("failed output returned %d", code)
				}
			}
		})
	}
}

func runbookOutputSample() upgradecheck.Runbook {
	return upgradecheck.Runbook{Scope: "Isolated sample.", Summary: "Check the source.",
		Steps: []string{"Run a copy rehearsal.", "Reopen the unchanged source."},
		Local: upgradecheck.CopyReport{SourceMajor: 17, TargetMajor: 19, Required: 1,
			Databases: []upgradecheck.CopyDatabase{{Name: "west", OID: 7,
				Gap: "Incomplete routine evidence."}}},
		Shared: []upgradecheck.Check{{
			Title: "Startup", Status: upgradecheck.Warn, Reason: "Correct the file.", Total: 1,
			Rows: []upgradecheck.Row{{"name": "io_workers"}},
		}},
		Text: []upgradecheck.DatabaseText{{Name: "west", OID: 7,
			Check: upgradecheck.Check{Title: "Text", Status: upgradecheck.Warn,
				Reason: "Compare stored data.", Total: 4,
				Rows: []upgradecheck.Row{{"name": "app.q\na", "kind": "stored"}}}}},
	}
}

func checkRunbookText(t *testing.T, r upgradecheck.Runbook, want int) {
	t.Helper()
	var b bytes.Buffer
	if got := writeRunbook(&b, r, false); got != want {
		t.Fatalf("text exit %d, want %d", got, want)
	}
	s := b.String()
	for _, word := range []string{r.Summary, r.Scope, "west", "Incomplete routine evidence.",
		"io_workers", "Correct the file.", "Compare stored data.", "app.q\\na", "1 of 4",
		"Run a copy rehearsal.", "Reopen the unchanged source."} {
		if !strings.Contains(s, word) {
			t.Errorf("missing %q: %s", word, s)
		}
	}
	if strings.Contains(s, "app.q\na") || strings.Contains(s, copyRemaining) {
		t.Errorf("unsafe identifier or obsolete guidance: %s", s)
	}
}
