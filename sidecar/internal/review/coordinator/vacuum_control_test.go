//go:build reviewinputs

package coordinator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

// Isolate lineage. Reuse only the four dead-tuple profiles from the blind tasks.
// Measure both versions through the real PostgreSQL snapshot reader and signal.
// The SQL fixture uses fresh disposable databases, never the benchmark's tables.
func TestVacuumIdentityControl(t *testing.T) {
	dir := os.Getenv("REVIEWINPUTS_DIR")
	if !filepath.IsAbs(dir) {
		t.Fatal("set REVIEWINPUTS_DIR to an absolute path")
	}
	root := filepath.Clean(dir) + "-vacuum"
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, tc := range heldOutCases() {
		if !tc.wantVacuum {
			continue
		}
		count++
		t.Run(tc.name, func(t *testing.T) {
			c, _ := pilotDatabase(t)
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			end := time.Now().UTC().Truncate(24 * time.Hour)
			seedDeadRows(t, ctx, c, tc, end)
			old := tableIdentity(t, ctx, c)
			stable, positive := vacuumObservation(t, ctx, c, end)
			if positive.State != "rising" || positive.Values["increase_rows"] != 1160000 ||
				positive.Values["first_dead_rows"] != 390000 || positive.Values["last_dead_rows"] != 1550000 ||
				stable.History == nil || stable.History.OID != old || positive.Evidence != stable.ID {
				t.Fatalf("stable table signal %+v, fact %+v", positive, stable)
			}
			replaceTableIdentity(t, ctx, c)
			next := tableIdentity(t, ctx, c)
			replaced, negative := vacuumObservation(t, ctx, c, end)
			n := len(replaced.DeadTuples)
			if next == old || negative.State != "unknown" || negative.Values["incomplete_tables"] != 1 ||
				replaced.History != nil || n < 3 || replaced.DeadTuples[n-3] != nil ||
				replaced.DeadTuples[n-1] == nil || *replaced.DeadTuples[n-1] != 1550000 {
				t.Fatalf("replacement signal %+v, fact %+v", negative, replaced)
			}
			writeInput(t, root, "lineage", "outcomes", tc.name, map[string]any{
				"prior_oid": old, "replacement_oid": next, "original_counts": tc.dead,
				"stable": positive, "changed_oid": negative})
		})
	}
	if count != 4 {
		t.Fatalf("vacuum controls %d, want 4", count)
	}
}

func seedDeadRows(t *testing.T, ctx context.Context, c *Coordinator, tc evalCase, end time.Time) {
	t.Helper()
	for i, dead := range tc.dead {
		at := end.AddDate(0, 0, i-len(tc.dead)).Add(12 * time.Hour)
		_, err := c.Pool.Exec(ctx, `INSERT INTO sage.snapshots(collected_at,category,data) VALUES
 ($1,'system','{"relation_stats_epoch":"2024-01-01T00:00:00Z"}'::jsonb),
 ($1,'tables',jsonb_build_array(jsonb_build_object('schemaname','public',
 'relname','pilot_ops','relid','public.pilot_ops'::regclass::oid::bigint,
 'n_live_tup',10000000,'n_dead_tup',$2::bigint)))`, at, dead)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func tableIdentity(t *testing.T, ctx context.Context, c *Coordinator) uint32 {
	t.Helper()
	var oid uint32
	err := c.Pool.QueryRow(ctx, `SELECT 'public.pilot_ops'::regclass::oid`).Scan(&oid)
	if err != nil || oid == 0 {
		t.Fatalf("fixture relation %d: %v", oid, err)
	}
	return oid
}

func replaceTableIdentity(t *testing.T, ctx context.Context, c *Coordinator) {
	t.Helper()
	_, err := c.Pool.Exec(ctx, `ALTER TABLE public.pilot_ops RENAME TO pilot_prior;
 CREATE TABLE public.pilot_ops(region text)`)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := c.Pool.Exec(ctx, `UPDATE sage.snapshots SET data=jsonb_set(data,'{0,relid}',
 to_jsonb('public.pilot_ops'::regclass::oid::bigint)) WHERE category='tables'
 AND collected_at=(SELECT max(collected_at) FROM sage.snapshots WHERE category='tables')`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark changed relation %s: %v", tag, err)
	}
}

func vacuumObservation(t *testing.T, ctx context.Context, c *Coordinator, end time.Time) (
	workpack.AutovacuumFact, Signal) {
	t.Helper()
	pack, err := workpack.Build(ctx, c.Pool, workpack.Request{Database: c.Database, Now: end,
		Window: workpack.DefaultWindowEnding(end), PGVersion: "17", Platform: "postgres", HourlyDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	var section workpack.Autovacuum
	err = json.Unmarshal(pack.File("autovacuum.json"), &section)
	if err != nil || len(section.Tables) != 1 {
		t.Fatalf("vacuum evidence %+v: %v", section, err)
	}
	return section.Tables[0], vacuumSignal(section)
}
