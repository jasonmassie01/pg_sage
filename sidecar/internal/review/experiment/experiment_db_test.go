package experiment

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/clone"
)

func TestMeasuredImprovementIsAnAdvisoryDraftOnly(t *testing.T) {
	p := fixture(t)
	c := cliff(t)
	got := p.runner.Candidate(t.Context(), c)
	if got.Status != "advisory" || got.Proposal == nil || !got.Fidelity.Matched ||
		got.Before == nil || got.Control == nil || got.After == nil || got.After.Actual != 1200 ||
		got.After.Estimate != 1200 || got.Control.ErrorRows <= got.After.ErrorRows ||
		got.Before.Target != 1 || got.Control.Target != 1 || got.After.Target != 100 {
		t.Fatalf("want measured improvement, got %+v", got)
	}
	if !got.Cost.Priced || got.Cost.Amount != 2 || got.Budget.TotalMS != 60000 ||
		got.Budget.MaxHeapBytes != 64<<20 || got.ReceiptID <= 0 || !got.Cleaned ||
		got.Request.EvidenceID != c.ID || len(got.Digest) != 64 || got.Digest != got.digest() {
		t.Fatalf("missing provenance or cleanup: %+v", got)
	}
	d := got.Proposal
	if d.Set.SQL != c.ForwardSQL || d.Restore != c.RollbackSQL ||
		d.Refresh.SQL != "ANALYZE public.events (status)" ||
		!d.Set.RequiresApproval || !d.Refresh.RequiresApproval || d.Refresh.StatementMS <= 0 ||
		d.Prior.Target != 1 || d.Prior.Inherited || d.Prior.RelationOID == 0 ||
		d.Prior.DatabaseOID == 0 ||
		!strings.Contains(d.RecoveryLimit, "planner statistics") {
		t.Fatalf("incomplete draft: %+v", d)
	}
	got.After.Actual++
	if got.Digest == got.digest() {
		t.Fatal("digest did not bind measurements")
	}
	p.verify(t, got, clone.StatusDestroyed, 1)
}

func TestInheritedTargetAndControlArePreservedWhenNoImprovement(t *testing.T) {
	p := fixture(t)
	const reset = `ALTER TABLE public.events ALTER COLUMN status SET STATISTICS -1;
  ANALYZE public.events(status)`
	exec(t, p.live, reset)
	exec(t, p.isolated, reset)
	q := request()
	q.Target, q.Probe = 1000, NotNull
	got := p.runner.Run(t.Context(), q)
	assertAdvisory(t, got, "improvement")
	if got.Fidelity.Source == nil || !got.Fidelity.Source.Inherited ||
		got.Fidelity.Source.Target != -1 || got.Control == nil || got.After == nil ||
		got.Control.Actual != 12000 || got.After.ErrorRows != 0 {
		t.Fatalf("inherited target or unchanged control lost: %+v", got)
	}
	p.verify(t, got, clone.StatusDestroyed, -1)
}

func TestRefuseSameServerEvenAtAnotherDatabase(t *testing.T) {
	p := fixture(t)
	p.provider.dsn = p.live.Config().ConnString()
	got := p.runner.Run(t.Context(), request())
	assertAdvisory(t, got, "isolation")
	if got.Before != nil {
		t.Fatal("unverified target measured")
	}
	p.verify(t, got, clone.StatusDestroyed, 1)
}

func TestRefuseWrongSizeAndStaleClone(t *testing.T) {
	for _, reason := range []string{"fidelity", "stale", "cancel", "cleanup", "create"} {
		t.Run(reason, func(t *testing.T) {
			p := fixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch reason {
			case "fidelity":
				exec(t, p.isolated, `DELETE FROM public.events WHERE status=1; ANALYZE public.events`)
			case "stale":
				p.provider.actualAge = 2 * time.Hour
			case "cancel":
				p.provider.afterCreate = cancel
			case "cleanup":
				p.provider.destroyErr = true
			case "create":
				p.provider.createErr = true
			}
			got := p.runner.Run(ctx, request())
			assertAdvisory(t, got, reason)
			if reason == "create" || reason == "cancel" {
				if reason == "cancel" && p.provider.destroyed.Load() != 1 {
					t.Fatal("cancellation left a provisioned database")
				}
				return
			}
			if reason == "cleanup" {
				if got.Cleaned || got.After == nil {
					t.Fatalf("cleanup must block a measured draft: %+v", got)
				}
				p.verify(t, got, clone.StatusDestroying, 1)
				return
			}
			if got.Before != nil {
				t.Fatal("refused clone measured")
			}
			p.verify(t, got, clone.StatusDestroyed, 1)
		})
	}
}

func TestRefuseStaleScopeAndUnreceiptedProvider(t *testing.T) {
	p := fixture(t)
	p.provider.age = 2 * time.Hour
	assertAdvisory(t, p.runner.Run(t.Context(), request()), "stale")
	p.provider.age = 0
	c := cliff(t)
	exec(t, p.live, `ALTER TABLE public.events ALTER COLUMN status SET STATISTICS 10`)
	assertAdvisory(t, p.runner.Candidate(t.Context(), c), "prior")
	exec(t, p.live, `ALTER TABLE public.events ALTER COLUMN status SET STATISTICS 0`)
	assertAdvisory(t, p.runner.Run(t.Context(), request()), "target")
	p.runner.Provider = p.provider
	assertAdvisory(t, p.runner.Run(t.Context(), request()), "receipt")
	if p.provider.created.Load() != 0 {
		t.Fatal("invalid request reached clone creation")
	}
}

func TestConcurrentRunsDoNotShareTheSameExperimentSlot(t *testing.T) {
	p := fixture(t)
	ready := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	p.provider.afterCreate = func() { once.Do(func() { close(ready); <-release }) }
	done := make(chan Result, 1)
	go func() { done <- p.runner.Run(t.Context(), request()) }()
	select {
	case <-ready:
	case got := <-done:
		t.Fatalf("first run stopped: %+v", got)
	case <-time.After(15 * time.Second):
		close(release)
		t.Fatal("first run did not reach create")
	}
	second := p.runner.Run(t.Context(), request())
	close(release)
	first := <-done
	assertAdvisory(t, second, "active")
	if first.Proposal == nil || p.provider.created.Load() != 1 {
		t.Fatalf("first result %+v, creations %d", first, p.provider.created.Load())
	}
	p.verify(t, first, clone.StatusDestroyed, 1)
}

func TestRefuseLiveDriftAndBusyClone(t *testing.T) {
	t.Run("source drift", func(t *testing.T) {
		p := fixture(t)
		p.provider.afterCreate = func() {
			exec(t, p.live, "ALTER TABLE public.events ALTER COLUMN status SET STATISTICS 2")
		}
		got := p.runner.Run(t.Context(), request())
		assertAdvisory(t, got, "drift")
		if got.After == nil || !got.Cleaned {
			t.Fatalf("missing measurements or cleanup: %+v", got)
		}
	})
	t.Run("busy", func(t *testing.T) {
		p := fixture(t)
		tx, err := p.isolated.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := tx.Exec(t.Context(), "LOCK TABLE public.events IN SHARE MODE"); err != nil {
			t.Fatal(err)
		}
		got := p.runner.Run(t.Context(), request())
		assertAdvisory(t, got, "busy")
		if got.Before != nil {
			t.Fatal("busy clone measured")
		}
		p.verify(t, got, clone.StatusDestroyed, 1)
	})
}

// review-rest-02: an insert-heavy source that grows by a page and is
// re-analyzed during the run still yields a draft.
func TestSourceDriftToleratesSmallGrowth(t *testing.T) {
	p := fixture(t)
	p.provider.afterCreate = func() {
		exec(t, p.live, `INSERT INTO public.events SELECT 1 FROM generate_series(1,200);
   ANALYZE public.events(status)`)
	}
	got := p.runner.Candidate(t.Context(), cliff(t))
	if got.Proposal == nil || !got.Cleaned || strings.Contains(got.Reason, "drift") {
		t.Fatalf("small growth discarded the run: %+v", got)
	}
	p.verify(t, got, clone.StatusDestroyed, 1)
}

// review-rest-04: an unreachable clone is not an isolation failure.
func TestRehearseUnreachableCloneReason(t *testing.T) {
	p := fixture(t)
	p.provider.dsn = "postgres://postgres:postgres@127.0.0.1:1/none?sslmode=disable" +
		"&connect_timeout=2"
	got := p.runner.Run(t.Context(), request())
	assertAdvisory(t, got, "unreachable")
	if strings.Contains(got.Reason, "isolation") || got.Before != nil || !got.Cleaned {
		t.Fatalf("unreachable clone: %+v", got)
	}
}

// review-rest-04: a probe with no matching rows on the clone is
// inconclusive, not "no improvement".
func TestRunZeroMatchProbeIsInconclusive(t *testing.T) {
	p := fixture(t)
	for _, pool := range []*pgxpool.Pool{p.live, p.isolated} {
		exec(t, pool, `DROP TABLE public.events; CREATE TABLE public.events(status integer);
   INSERT INTO public.events SELECT CASE WHEN i%100<85 THEN 1
    WHEN i%100<95 THEN 2 ELSE i END FROM generate_series(1,12000) i;
   ALTER TABLE public.events ALTER COLUMN status SET STATISTICS 1;
   ANALYZE public.events(status)`)
	}
	got := p.runner.Run(t.Context(), request())
	assertAdvisory(t, got, "matched no rows")
	if got.After == nil || got.After.Actual != 0 || !got.Cleaned {
		t.Fatalf("zero-match run: %+v", got)
	}
	p.verify(t, got, clone.StatusDestroyed, 1)
}
