package analyzer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/testsupport/lockqueue"
)

func TestIncidentHoldNoMigrationWatcher(t *testing.T) {
	for _, readers := range []int{4, 0} {
		t.Run(fmt.Sprint(readers), func(t *testing.T) {
			pool := phase2Pool(t)
			q := lockqueue.Start(t, os.Getenv("SAGE_DATABASE_URL"), "public.hold_q", readers)
			cfg := phase2Config()
			cfg.Analyzer.LockChain = signalCfg()
			ctx := context.Background()
			if fs, err := ProbeLockChains(ctx, pool, cfg, nil); err != nil || len(fs) != 0 {
				t.Fatalf("new queue should not alert yet: %v (%v)", fs, err)
			}
			fs, err := ProbeLockChainsAt(ctx, pool, cfg, nil, func() time.Time {
				return time.Now().Add(time.Minute)
			})
			if err != nil {
				t.Fatal(err)
			}
			if readers == 0 {
				if len(fs) != 0 {
					t.Fatalf("a change waiting alone raised an alert: %v", fs)
				}
				return
			}
			want := fmt.Sprintf("Stop the waiting change first. Process %d waits for process %d",
				q.DDL, q.Root)
			for _, f := range fs {
				if f.Detail["pid"] != q.Root {
					continue
				}
				if f.RecommendedSQL != "" || f.ActionRisk != "" ||
					f.Detail["queued_ddl_pid"] != q.DDL || !strings.Contains(f.Recommendation, want) ||
					strings.Contains(f.Recommendation, "migration_safety") ||
					(readers == 4 && !strings.Contains(f.Recommendation, "4 sessions wait behind it")) {
					t.Fatalf("root remedy %q %q", f.RecommendedSQL, f.Recommendation)
				}
				return
			}
			t.Fatalf("missing reader %d in %d findings", q.Root, len(fs))
		})
	}
}

// The rule reads immutable snapshots and never executes a query.
func TestIncidentHoldEffectiveFactor(t *testing.T) {
	for _, factor := range []string{"", "bad", "Inf", "NaN", "-1", "0", "0.01", "0.05", "0.2"} {
		t.Run("server="+factor, func(t *testing.T) {
			table := avTuneTable("public", "orders", 1_200_000, 1_200_000, 0)
			snap := &collector.Snapshot{Tables: []collector.TableStats{table}}
			if factor != "" {
				snap.ConfigData = avHoldSettings(factor)
			}
			got := avFindings(t, snap)
			if factor != "0.2" {
				if len(got) != 0 {
					t.Errorf("%d findings with server factor %q", len(got), factor)
				}
			} else if len(got) != 1 || !strings.Contains(got[0].RecommendedSQL, "= 0.05)") ||
				!strings.Contains(got[0].Recommendation, "0.2") ||
				strings.Contains(got[0].Recommendation, "default 0.20") ||
				got[0].Detail["effective_scale_factor"] != 0.2 {
				t.Errorf("wrong effective factor: %+v", got)
			}
			snap.Tables[0].Reloptions = []string{"autovacuum_vacuum_scale_factor=0.1"}
			got = avFindings(t, snap)
			if len(got) != 1 || !strings.Contains(got[0].Recommendation, "0.1") ||
				got[0].Detail["effective_scale_factor"] != 0.1 {
				t.Errorf("table factor must override %q", factor)
			}
		})
	}
}

func avHoldSettings(factor string) *collector.ConfigSnapshot {
	return &collector.ConfigSnapshot{PGSettings: []collector.PGSetting{
		{Name: "autovacuum_vacuum_scale_factor", Setting: factor},
	}}
}
