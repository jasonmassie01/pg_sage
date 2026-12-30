package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Deterministic snapshots stress the state machine and cancellation. Physical
// source membership, the PG19 CLI and real catalogs are exercised separately.
func planSample(t *testing.T, edit func(int, *copySnapshot) error) Runbook {
	t.Helper()
	o, base := copyFixture()
	base.Members[2].Name = "west"
	n := 0
	return buildRunbook(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
		n++
		if !q.Runbook || n > 5 || q.Inventory != (n == 1 || n == 5) {
			t.Fatalf("unexpected snapshot request %d: %+v", n, q)
		}
		s := base
		if n == 1 {
			s.Shared = []Check{
				{ID: "shared_objects", Status: Pass},
				{ID: "startup_settings", Status: Pass},
				{ID: "checksums", Status: Pass, Total: 1, Rows: []Row{{"initdb": "--data-checksums"}}},
			}
		} else if !q.Inventory {
			if q.DB != base.Members[n-2] || q.Expected != base.ID {
				t.Fatal("wrong copy or member")
			}
			s.DB = q.DB
			s.Checks = append([]Check{}, s.Checks...)
			s.Text = &Check{ID: "U5", Status: Pass, Totals: map[string]int{"index": 0}}
		}
		if edit != nil {
			err := edit(n, &s)
			return s, err
		}
		return s, nil
	})
}

func TestRehearsalRunbook(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	if r.Status != Pass || !r.Complete || r.Local.System != "1738" || r.Local.Required != 3 ||
		len(r.Shared) != 3 || len(r.Text) != 3 || r.Text[2].OID != 16398 ||
		r.Text[2].Name != "west" || r.Text[2].Check.Status != Pass || r.ScanMS < 0 {
		t.Fatalf("incomplete evidence: %+v", r)
	}
	if !strings.Contains(r.Summary, "rehears") || strings.Contains(r.Summary, "safe") {
		t.Fatalf("scoped summary: %s", r.Summary)
	}
	steps := strings.Join(r.Steps, " ")
	for _, s := range []string{"--data-checksums", "extensions", "pg_upgrade --check",
		"--copy", "row counts", "tim", "JIT", "lz4", "VACUUM", "before writes", "owner"} {
		if !strings.Contains(steps, s) {
			t.Errorf("missing %q: %s", s, steps)
		}
	}
}

func TestRehearsalMissingEvidence(t *testing.T) {
	for _, mode := range []string{"missing", "nil", "wrong", "renamed", "version",
		"unknown", "uncounted", "gap", "extra", "empty flag", "late"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				if n == 1 {
					changePlanShared(mode, s)
				}
				if n == 4 {
					changePlanMember(mode, s)
				}
				if n == 5 && mode == "late" {
					return errors.New("late failure")
				}
				return nil
			})
			if r.Status != Unknown || r.Complete || !strings.Contains(r.Summary, "incomplete") {
				t.Fatalf("false clearance on %s: %+v", mode, r)
			}
			if (mode == "version" || mode == "renamed") && r.Text[2].Check.Status == Pass {
				t.Fatal("used evidence from a different snapshot")
			}
		})
	}
}

func changePlanShared(mode string, s *copySnapshot) {
	switch mode {
	case "missing":
		s.Shared = s.Shared[:2]
	case "extra":
		s.Shared = append(s.Shared, s.Shared[0])
	case "wrong":
		s.Shared[1].ID = "shared_objects"
	case "empty flag":
		s.Shared[2].Rows[0]["initdb"] = "unknown"
	case "gap":
		s.Shared[1].Incomplete = true
	case "uncounted":
		s.Shared[0].Total = 1
	}
}

func changePlanMember(mode string, s *copySnapshot) {
	switch mode {
	case "nil":
		s.Text = nil
	case "unknown":
		s.Text.Status = Unknown
	case "renamed":
		s.DB.Name = "east"
	case "version":
		s.ID.Version++
	}
}

func TestRehearsalMixed(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprint(interrupted), func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				switch n {
				case 1:
					s.Shared[0] = Check{ID: "shared_objects", Status: Block, Total: 1,
						Rows:   []Row{{"kind": "encoding", "object": "7"}},
						Reason: "Plan a dump and restore for databases using MULE_INTERNAL."}
				case 3:
					s.Checks[0] = Check{ID: "database_defaults", Status: Block, Total: 1,
						Rows: []Row{{"name": stringMode}}}
					if interrupted {
						s.Text = nil
						return context.Canceled
					}
				}
				return nil
			})
			if r.Status != Block || r.Complete == interrupted || len(r.Text) != 3 ||
				r.Local.Blockers != 1 || !strings.Contains(r.Summary, "block") ||
				!strings.Contains(r.Shared[0].Reason, "MULE_INTERNAL") {
				t.Fatalf("lost evidence or gap: %+v", r)
			}
			if interrupted && (r.Text[0].Check.Status != Pass ||
				r.Text[2].Check.Status != Unknown || !strings.Contains(r.Summary, "incomplete")) {
				t.Fatalf("false evidence on interruption: %+v", r)
			}
		})
	}
}

func TestRehearsalReview(t *testing.T) {
	for _, sample := range []string{"stored", "review", "locks", "sample"} {
		t.Run(sample, func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				if n == 1 {
					s.Shared[2].Rows[0]["initdb"] = "--no-data-checksums"
					if sample == "locks" {
						s.Shared[1] = Check{ID: "startup_settings", Status: Warn, Total: 1,
							Reason: lockReview, Rows: []Row{{"name": lockSetting}}}
					}
				}
				if n == 3 && sample != "locks" {
					s.Text.Status = Warn
					s.Text.Total = 1
					s.Text.Incomplete = sample == "review"
					if sample == "sample" {
						s.Text.Total = MaxRows + 1
					}
					s.Text.Rows = []Row{{"name": "app.terms", "kind": "stored"}}
					s.Text.Reason = storedGuidance
				}
				return nil
			})
			missing := sample == "review" || sample == "sample"
			if r.Complete == missing || r.Status != Warn && !missing ||
				r.Status != Unknown && missing || r.Local.Status != Pass ||
				!strings.Contains(strings.Join(r.Steps, " "), "--no-data-checksums") {
				t.Fatalf("review or incomplete evidence lost: %+v", r)
			}
			if sample == "locks" && !strings.Contains(r.Summary, "lock") ||
				sample == "stored" && !strings.Contains(r.Summary, "postgres") {
				t.Fatalf("not actionable: %s", r.Summary)
			}
		})
	}
}

func TestRehearsalInvalid(t *testing.T) {
	o, _ := copyFixture()
	mustNotRead := func(context.Context, copyRequest) (copySnapshot, error) {
		t.Fatal("attempted access after invalid request")
		return copySnapshot{}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, r := range []Runbook{
		buildRunbook(nil, o, mustNotRead), buildRunbook(ctx, o, mustNotRead),
		buildRunbook(t.Context(), CopyOptions{}, mustNotRead), ScanRunbook(ctx, o),
		ScanRunbook(t.Context(), CopyOptions{}), ScanRunbook(nil, o),
	} {
		if r.Complete || r.Status != Unknown || r.Local.Problem == "" ||
			!strings.Contains(r.Summary, "incomplete") || len(r.Steps) == 0 {
			t.Fatalf("unsafe invalid plan: %+v", r)
		}
	}
}

// The same plan goes to the JSON and plain readers. Scan a changed inventory
// last, after the original checksum setting and rows have already been read.
func TestRehearsalRunbookBindsSource(t *testing.T) {
	for _, mode := range []string{"clean", "block", "changed", "warning", "missing"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				switch {
				case n == 1 && mode == "block":
					s.Shared[0] = Check{ID: "shared_objects", Status: Block, Total: 1,
						Rows: []Row{{"kind": "database", "object": "17"}}}
				case n == 1 && mode == "warning":
					s.Shared[1] = Check{ID: "startup_settings", Status: Warn, Total: 1,
						Rows: []Row{{"name": lockSetting}}}
				case n == 1 && mode == "missing":
					s.ID.System = ""
				case n == 5 && mode == "changed":
					s.Members = s.Members[:2]
				}
				return nil
			})
			if mode == "missing" {
				if len(r.Steps) != 1 || !strings.HasPrefix(r.Steps[0], "Stop") {
					t.Fatalf("gave steps after a failed opening: %q", r.Steps)
				}
				return
			}
			if len(r.Steps) < 3 || strings.Contains(r.Steps[0], "preview") != (mode != "clean") {
				t.Errorf("failed to distinguish preview from valid instructions: %q", r.Steps)
			}
			body := strings.Join(r.Steps, " ")
			requireOrder := []string{"same isolated copy", "restore or change", "scan again",
				"new report", "initdb --data-checksums", "pg_upgrade --copy",
				"rebuild scripts", "Compare row counts", "before writes"}
			for _, step := range requireOrder {
				_, rest, ok := strings.Cut(body, step)
				if !ok {
					t.Fatalf("missing or misplaced %q in %q", step, r.Steps)
				}
				body = rest
			}
		})
	}
}

func TestRehearsalRunbookRecheck(t *testing.T) {
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprint(gap), func(t *testing.T) {
			t.Parallel()
			r := planSample(t, func(n int, s *copySnapshot) error {
				if n == 2 {
					s.Text.Total, s.Text.Totals["review"] = 1, 1
					s.Text.Rows = []Row{{"name": "orders", "kind": "review"}}
					s.Text.Incomplete, s.Text.Status = true, Warn
				}
				if gap && n == 4 {
					s.Text = nil
				}
				return nil
			})
			if r.Complete || r.Status != Unknown || !strings.Contains(r.Summary, "incomplete") {
				t.Fatalf("unresolved text checks lost: %s", r.Summary)
			}
			body := strings.Join(r.Steps, " ")
			for _, want := range []string{"Hold", "missing evidence", "upgraded copy",
				"record the results", "mismatch", "keep traffic off", "test fallback"} {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q with other gap %t: %q", want, gap, r.Steps)
				}
			}
			if !strings.Contains(r.Summary, "compare") ||
				!strings.Contains(r.Summary, "upgraded copy") {
				t.Errorf("manual review mistaken for a missing read: %s", r.Summary)
			}
		})
	}
}
