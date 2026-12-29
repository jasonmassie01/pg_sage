package upgradecheck

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/schema"
)

// Capture only finding closures. The two analyzers can reach this sink together.
type historySink struct {
	mu     sync.Mutex
	events []notify.Event
}

func (*historySink) AlertsFindings() bool { return true }

func (s *historySink) Dispatch(_ context.Context, e notify.Event) error {
	if e.Type == "finding_resolved" && e.Data["category"] == Category {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.events = append(s.events, e)
	}
	return nil
}

func pastBlocker(source, target int, check string) analyzer.Finding {
	r := Report{SourceMajor: source, Target: Target{Major: target, Method: PGUpgrade}}
	return finding(r, Check{ID: check, Status: Block, Title: "Prerequisite",
		Reason: "This check needs review."})
}

// The retained findings are supplied history. Only the current major comes from
// PostgreSQL. A later threshold lets the same deferred path run on the newest version.
func TestDeferredSourceHistory(t *testing.T) {
	d := newDB(t, "")
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	target := max(19, d.major+1)
	old := pastBlocker(14, min(18, d.major), "U4")
	current := pastBlocker(d.major, target, "U4")
	bad := pastBlocker(14, 19, "U6")
	bad.Detail["source_major"] = d.major + 1
	unknown := pastBlocker(14, 18, "U1")
	unknown.Detail = nil
	renamed := pastBlocker(14, 18, "U2")
	renamed.ObjectIdentifier += " (unmatched)"
	later := pastBlocker(d.major+1, target+1, "U3")
	keep := []analyzer.Finding{current, bad, unknown, renamed, later}
	retire := d.major > 14
	all := keep
	if retire {
		all = append(all, old)
	}
	if err := analyzer.UpsertFindings(d.ctx, d.pool, all); err != nil {
		t.Fatal(err)
	}
	sink := &historySink{}
	runHistoryCycles(t, d, sink, 1, false)
	if n := countRows(t, d, `SELECT count(*) FROM sage.findings
		WHERE category=$1 AND status='open'`, Category); n != len(all) || len(sink.events) != 0 {
		t.Fatalf("failed monitor read changed open history: %d of %d still open", n, len(all))
	}
	runHistoryCycles(t, d, sink, 2, true)
	runHistoryCycles(t, d, sink, 1, true)
	for _, f := range keep {
		n := countRows(t, d, `SELECT count(*) FROM sage.findings WHERE category=$1
			AND object_identifier=$2 AND status='open' AND resolved_at IS NULL`,
			Category, f.ObjectIdentifier)
		if n != 1 {
			t.Errorf("unchecked finding lost: %q open=%d", f.ObjectIdentifier, n)
		}
	}
	checkRetirement(t, d, sink, old, retire)
}

func checkRetirement(t *testing.T, d liveDB, s *historySink, old analyzer.Finding, retire bool) {
	t.Helper()
	if !retire {
		if len(s.events) != 0 {
			t.Errorf("on oldest source, no retirement expected: %+v", s.events)
		}
		return
	}
	n := countRows(t, d, `SELECT count(*) FROM sage.findings WHERE category=$1
		AND object_identifier=$2 AND status='resolved' AND resolved_at IS NOT NULL
		AND detail->>'resolution'='identity_retired' AND detail->>'status'='block'`,
		Category, old.ObjectIdentifier)
	if n != 1 || len(s.events) != 1 {
		t.Fatalf("want exactly one retired prior source, rows=%d events=%+v", n, s.events)
	}
	e := s.events[0]
	want := notify.FindingResolvedEvent(old.Title, d.name, Category,
		old.ObjectIdentifier, old.Severity)
	if !e.Resolve || e.DedupKey != want.DedupKey || !strings.HasPrefix(e.Subject, "Retired") ||
		!strings.Contains(e.Body, "Recovery remains unverified") ||
		e.Data["resolution"] != "identity_retired" {
		t.Errorf("retirement must preserve key and avoid a recovery claim: %+v", e)
	}
}

func runHistoryCycles(t *testing.T, d liveDB, sink *historySink, peers int, readable bool) {
	t.Helper()
	var version int
	if err := d.pool.QueryRow(d.ctx, versionSQL).Scan(&version); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	var running []*historyCycle
	for range peers {
		cfg := config.DefaultConfig()
		cfg.Collector.IntervalSeconds, cfg.Analyzer.IntervalSeconds = 3600, 3600
		cfg.Safety.CPUCeilingPct = 100
		h := &historyCycle{t: t, superseded: make(chan struct{}, 1)}
		c := collector.New(d.pool, cfg, version, h.record)
		a := analyzer.New(d.pool, cfg, c, nil, nil, nil, nil, h.record)
		a.WithDatabaseName(d.name)
		a.WithDispatcher(sink)
		source := d.pool
		if !readable {
			source = nil
		}
		m := NewMonitor(source, MonitorOptions{TargetMajor: max(19, d.major+1),
			Due: func(int, time.Time) bool { return false }})
		a.WithSupplementalDetector(m)
		h.a = a
		running = append(running, h)
		wg.Go(func() { c.Run(ctx) })
		wg.Go(func() { a.Run(ctx) })
	}
	for _, h := range running {
		select {
		case <-h.a.ReviewReady():
		case <-h.superseded:
			if err := h.a.CheckAgain(ctx); err != nil {
				t.Fatalf("follow-up cycle failed: %T", err)
			}
		case <-ctx.Done():
			t.Fatalf("analyzer did not finish deferred cycle: %v", ctx.Err())
		}
	}
}

// The losing subscription inventory cannot emit ReviewReady. Ask that peer
// for a new collection. All peer runs must succeed within the original deadline.
type historyCycle struct {
	t          *testing.T
	a          *analyzer.Analyzer
	superseded chan struct{}
}

func (h *historyCycle) record(level, msg string, args ...any) {
	if level != "ERROR" {
		return
	}
	for _, arg := range args {
		e, ok := arg.(error)
		if ok && strings.Contains(e.Error(), "superseded by another analyzer") {
			h.t.Log("competing subscription inventory, require a new analysis")
			select {
			case h.superseded <- struct{}{}:
			default:
			}
			return
		}
	}
	h.t.Errorf("unexpected analyzer error at %s", msg)
}
