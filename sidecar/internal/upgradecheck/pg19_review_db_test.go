package upgradecheck

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// This is a pending file entry, never reloaded. Only on the guarded second
// disposable test cluster. Refuse to touch a pre-existing configuration.
func stagePendingStrings(t *testing.T, d liveDB) {
	t.Helper()
	var count int
	err := d.pool.QueryRow(d.ctx, `SELECT count(*) FROM pg_catalog.pg_file_settings
       WHERE name='standard_conforming_strings' OR error IS NOT NULL`).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("expected a clean exclusive file: %d rows, %v", count, err)
	}
	d.exec(t, "ALTER SYSTEM SET standard_conforming_strings = off")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := d.pool.Exec(ctx, "ALTER SYSTEM RESET standard_conforming_strings"); err != nil {
			t.Errorf("remove pending setting: %v", err)
		}
	})
	var effective string
	err = d.pool.QueryRow(d.ctx, "SHOW standard_conforming_strings").Scan(&effective)
	if err != nil || effective != "on" {
		t.Fatalf("effective strings=%s, err=%v", effective, err)
	}
}

func TestPG19ReviewFileAndOverflow(t *testing.T) {
	testdb.SkipUnlessLive(t)
	d := newDBOn(t, testdb.Exclusive(t, "inspect a pending setting without reloading"), "")
	if d.major >= 19 {
		// PG19 cannot stage a disabled string mode. Check the default file on
		// the new catalog independently of the public same-major refusal.
		tx, in := currentCatalog(t, d)
		in.src.major = 18
		got, err := checkSettings(d.ctx, tx, in)
		if err != nil || got.Status != Pass || got.Total != 0 {
			t.Fatalf("PG19 clean catalog: %+v err=%v", got, err)
		}
		return
	}
	db := pgx.Identifier{d.name}.Sanitize()
	d.exec(t, "ALTER DATABASE "+db+" SET standard_conforming_strings = on")
	d.pool.Reset()
	stagePendingStrings(t, d)
	target := Target{Major: 19, Method: PGUpgrade}
	pending := pg19Settings(t, d, target)
	if pending.Status != Warn || pending.Total != 1 || len(pending.Rows) != 1 ||
		pending.Rows[0]["name"] != stringMode || pending.Rows[0]["source"] != "configuration file" ||
		!strings.Contains(pending.Reason, "startup") {
		t.Errorf("pending file was masked by a valid database default: %+v", pending)
	}
	for i := 0; i < MaxRows; i++ {
		name := pgx.Identifier{"public", fmt.Sprintf("risk_%02d", i)}.Sanitize()
		d.exec(t, "CREATE FUNCTION "+name+"() RETURNS int LANGUAGE sql "+
			"SET escape_string_warning = on AS 'SELECT 1'")
	}
	mixed := pg19Settings(t, d, target)
	if mixed.Status != Block || mixed.Total != MaxRows+1 || len(mixed.Rows) != MaxRows ||
		!strings.Contains(mixed.Reason, "escape_string_warning") ||
		!strings.Contains(mixed.Reason, stringMode) || !strings.Contains(mixed.Reason, "startup") ||
		!strings.Contains(fmt.Sprint(mixed.Rows), "configuration file") {
		t.Errorf("a capped sample lost a risk: total=%d reason=%s", mixed.Total, mixed.Reason)
	}
}

func TestPG19ReviewStoredOverflow(t *testing.T) {
	d := newDB(t, "")
	if d.major >= 19 {
		checkFileDenial(t, d, false)
		return
	}
	d.exec(t, `CREATE FUNCTION public.last_risk() RETURNS int LANGUAGE sql
        SET standard_conforming_strings=off AS 'SELECT 0'`)
	for i := 1; i <= MaxRows; i++ {
		name := pgx.Identifier{"public", fmt.Sprintf("first_%02d", i)}.Sanitize()
		d.exec(t, "CREATE FUNCTION "+name+"() RETURNS int LANGUAGE sql "+
			"SET escape_string_warning = on AS 'SELECT 1'")
		if i < MaxRows-1 {
			continue
		}
		got := pg19Settings(t, d, Target{Major: 19})
		if got.Status != Block || got.Total != i+1 || len(got.Rows) != MaxRows ||
			!strings.Contains(got.Reason, stringMode) ||
			!strings.Contains(got.Reason, "escape_string_warning") ||
			!strings.Contains(fmt.Sprint(got.Rows), "last_risk") {
			t.Errorf("after %d settings: total=%d reason=%s", i+1, got.Total, got.Reason)
		}
	}
}

func TestPG19ReviewFileDenial(t *testing.T) {
	d := newDB(t, "")
	checkFileDenial(t, d, false)
	if d.major < 19 {
		d.exec(t, `CREATE FUNCTION public.needs_reset() RETURNS int LANGUAGE sql
            SET escape_string_warning=on AS 'SELECT 1'`)
		checkFileDenial(t, d, true)
	}
}

func checkFileDenial(t *testing.T, d liveDB, block bool) {
	t.Helper()
	role := pgx.Identifier{"limited_" + randomSuffix(t)}.Sanitize()
	d.exec(t, "CREATE ROLE "+role+" NOLOGIN")
	t.Cleanup(func() { d.exec(t, "DROP ROLE "+role) })
	tx, in := currentCatalog(t, d)
	if _, err := tx.Exec(d.ctx, "SET LOCAL ROLE "+role); err != nil {
		t.Fatalf("local role: %v", err)
	}
	in.src.major = min(d.major, 18)
	in.target = Target{Major: 19, Method: PGUpgrade}
	got, err := checkSettings(d.ctx, tx, in)
	want := Unknown
	if block {
		want = Block
	}
	if err != nil || got.Status != want || got.SQLState != "42501" ||
		!strings.Contains(strings.ToLower(got.Reason), "configuration") ||
		(block && (got.Total != 1 || !strings.Contains(fmt.Sprint(got.Rows), "needs_reset"))) {
		t.Errorf("restricted file view, stored blocker=%t: %+v err=%v", block, got, err)
	}
	var n int
	if err := tx.QueryRow(d.ctx, "SELECT 42").Scan(&n); err != nil || n != 42 {
		t.Fatalf("probe poisoned the rest of the snapshot: %d err=%v", n, err)
	}
}

func TestPG19ReviewSlotSourceScope(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	slot := "review_" + randomSuffix(t)
	createUpgradeSlot(t, d, slot)
	tx, in := currentCatalog(t, d)
	in.src.major = min(d.major, 18)
	in.target = Target{Major: 19, Method: PGUpgrade}
	got, err := checkReplication(d.ctx, tx, in)
	want := Unknown
	if d.major < 17 {
		want = Block
	}
	if err != nil || got.Status != want || got.Total != 1 || len(got.Rows) != 1 ||
		got.Rows[0]["slot"] != slot || got.Rows[0]["plugin"] != "test_decoding" ||
		(want == Unknown && !strings.Contains(got.Reason, "output_plugin_libraries")) {
		t.Fatalf("unverified target for real slot: %+v err=%v", got, err)
	}
}

func TestPG19ReviewConcurrentEvaluation(t *testing.T) {
	d := newDB(t, "")
	m := NewMonitor(d.pool, MonitorOptions{Due: func(int, time.Time) bool { return true }})
	detector, ok := any(m).(interface {
		DetectEvaluated(context.Context) ([]analyzer.Finding, []string, error)
	})
	if !ok {
		t.Fatal("monitor cannot return its own evaluated categories with the result")
	}
	var group sync.WaitGroup
	var completed atomic.Int32
	for range 3 {
		group.Add(1)
		go func() {
			defer group.Done()
			findings, cats, err := detector.DetectEvaluated(d.ctx)
			if err != nil {
				t.Errorf("detect: %v", err)
				return
			}
			if len(cats) == 0 && len(findings) == 0 {
				return
			}
			if len(cats) != 1 || cats[0] != Category {
				t.Errorf("unattributed result: %v", cats)
				return
			}
			completed.Add(1)
		}()
	}
	group.Wait()
	if completed.Load() != 1 || len(m.LastEvaluatedCategories()) != 0 {
		t.Fatalf("completed=%d latest=%v", completed.Load(), m.LastEvaluatedCategories())
	}
}
