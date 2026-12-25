package firstlook

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentposture"
)

// A detector may reach a row limit without finding any exposure. Supply the
// bounded membership input to the real AP-06 and run its catalog query on PG.
// No shared state. Every pass owns its transaction and detector input.
type limitedMembership struct{ agentposture.Detector }

func (d limitedMembership) Detect(ctx context.Context, in agentposture.Input) (
	[]agentposture.Finding, error) {
	in.Env.ViaTruncated = []agentposture.Truncation{{Arm: "memberships", Limit: 400}}
	return d.Detector.Detect(ctx, in)
}

func TestPostureLimitEmptyReadAndVersionSkip(t *testing.T) {
	pool, ctx := livePool(t)
	d, found := agentposture.Default().Get("AP-06")
	if !found {
		t.Fatal("missing built-in detector AP-06")
	}
	for _, cut := range []bool{false, true} {
		var detector agentposture.Detector = d
		if cut {
			detector = limitedMembership{d}
		}
		r, err := Run(ctx, pool, postureOptions(t, detector))
		if err != nil {
			t.Fatal(err)
		}
		c := checkStatus(r, "AP-06")
		if c.Status != CheckOK || c.Truncated != cut || c.Section != SectionAgentPosture ||
			!strings.Contains(c.Note, "skipped:") || countItems(r, c.Rule) != 0 {
			t.Fatalf("limited=%v, want empty read with version note, got %+v", cut, c)
		}
		if strings.Contains(c.Note, "memberships: first 400 rows read") != cut {
			t.Fatalf("limited=%v, unexpected membership note %q", cut, c.Note)
		}
		want := CheckCounts{Total: 1}
		if cut {
			want.Truncated = 1
		}
		if got := CountChecks(r.Checks, SectionAgentPosture); got != want {
			t.Fatalf("posture counters %+v, want %+v", got, want)
		}
		if n := SummaryOf(r).Checks; n.Truncated != 0 || n.Total == 0 {
			t.Fatalf("posture leaked into catalog counters %+v", n)
		}
		assertPostureStored(t, r, c)
	}
}

func assertPostureStored(t *testing.T, r Report, want Check) {
	t.Helper()
	pool, ctx := livePool(t)
	s := NewStore(pool)
	r.Database = uniqueSchema("posture_limit_")
	cleanReports(t, ctx, s, r.Database)
	id, err := s.Save(ctx, r)
	if err != nil || id <= 0 {
		t.Fatalf("save id %d error %v", id, err)
	}
	got, found, err := s.Latest(ctx, r.Database)
	if err != nil || !found || got.ID != id || checkStatus(got, want.Rule) != want {
		t.Fatalf("stored id %d, check %+v, error %v", got.ID, checkStatus(got, want.Rule), err)
	}
	summary, found, err := s.LatestSummary(ctx, r.Database)
	if err != nil || !found || summary.Checks != SummaryOf(r).Checks {
		t.Fatalf("catalog counters %+v, error %v", summary.Checks, err)
	}
}

// A bounded read and a cap on retained findings are independent.
type limitedFindings struct {
	postureFake
	cut bool
}

func (d limitedFindings) Detect(ctx context.Context, in agentposture.Input) (
	[]agentposture.Finding, error) {
	if d.cut {
		in.Truncated("tables", 5)
		in.Truncated("views", 2)
	}
	return d.postureFake.Detect(ctx, in)
}

func TestPostureLimitBothKindsAndRetry(t *testing.T) {
	pool, ctx := livePool(t)
	for _, cut := range []bool{false, true} {
		for _, capAt := range []int{1, 2} {
			d := limitedFindings{postureFake{"AP-03", "SELECT 'a' UNION ALL SELECT 'b'", nil}, cut}
			opts := postureOptions(t, d)
			opts.Thresholds.MaxItemsPerRule = capAt
			prev := Report{Database: "app", Retryable: []string{"AP-03"}, Checks: []Check{
				{Rule: "AP-03", Section: SectionAgentPosture,
					Status: CheckDegraded, Note: "timeout"},
			}}
			r, err := Retry(ctx, pool, opts, prev)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			c := checkStatus(r, "AP-03")
			if c.Status != CheckFinding || c.Truncated != (cut || capAt < 2) ||
				!c.Retried || !strings.Contains(c.Note, "first attempt: timeout") ||
				strings.Contains(c.Note, "1 more not shown") != (capAt < 2) ||
				strings.Contains(c.Note, "tables: first 5 rows read") != cut ||
				strings.Contains(c.Note, "views: first 2 rows read") != cut ||
				countItems(r, c.Rule) != capAt || len(r.Retryable) != 0 {
				t.Fatalf("cut=%v cap=%d check=%+v items=%d", cut, capAt, c, len(r.Items))
			}
			n := CountChecks(r.Checks, SectionAgentPosture)
			if n.Total != 1 || n.Degraded != 0 || n.Truncated > 1 ||
				(n.Truncated == 1) != c.Truncated {
				t.Fatalf("unexpected counts after retry %+v for %+v", n, c)
			}
		}
	}
}
