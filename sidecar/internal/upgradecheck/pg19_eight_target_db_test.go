package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// BuildBrief does not run for a same-major request. On the newest major
// exercise U2 directly, with the same pair of real pools as the other runs.
func TestPG19EightEmptyComparison(t *testing.T) {
	d, member := newDB(t, ""), newDB(t, "")
	tx, in := currentCatalog(t, d)
	in.target.Method = PGUpgrade
	in.opts = Options{TargetDB: member.pool, TargetDatabase: member.name}
	for _, major := range []int{d.major, d.major + 1} {
		in.opts.brief, in.target.Major = &briefFacts{}, major
		before := member.pool.Stat().AcquireCount()
		c, err := runOne(d.ctx, tx, checks()[1], in)
		if err != nil || len(c.Rows) != 0 || c.Total != 0 {
			t.Fatalf("unexpected extension inventory: %+v %v", c, err)
		}
		if n := member.pool.Stat().AcquireCount() - before; n != 1 {
			t.Errorf("PG%d comparison used %d target snapshots, want 1", major, n)
		}
		if major == d.major && c.Status != Pass {
			t.Errorf("same-major catalog control: %+v", c)
		}
		if major != d.major {
			r := truthReport(c, PGUpgrade)
			r.Target, r.TargetDatabase = in.target, member.name
			b := newBrief(r, *in.opts.brief, BriefOptions{})
			if c.Status != Unknown || !strings.Contains(c.Reason, member.name) {
				t.Errorf("an empty source concealed a wrong-major member: %+v", c)
			}
			checkEmptyComparison(t, b, member.name)
		}
	}
	if d.major < 19 {
		before := member.pool.Stat().AcquireCount()
		b, err := BuildBrief(d.ctx, d.pool, in.target, BriefOptions{Options: in.opts})
		if err != nil || member.pool.Stat().AcquireCount()-before != 1 {
			t.Errorf("whole brief must check the selected member once: %v", err)
		}
		checkEmptyComparison(t, b, member.name)
	}
}

func checkEmptyComparison(t *testing.T, b Brief, name string) {
	t.Helper()
	s := b.ExtensionPath
	if s.State != SectionUnknown || len(s.Items) != 0 || s.Total != 0 ||
		!slices.Contains(b.Blockers.Unknown, "U2") || !strings.Contains(s.Reason, name) ||
		!strings.Contains(stepIndex(t, b, "extension_path").Detail, "not the target") {
		t.Errorf("lost selected member mismatch in empty brief: %+v %+v", s, b.Blockers)
	}
}

func TestPG19EightEarlierOffer(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"rds", "aurora", "self-managed"} {
		r := truthReport(Check{}, PGUpgrade)
		r.SourceMajor, r.Target.Major, r.Target.Provider = 16, 17, provider
		r.CheckedAt = at("2026-12-28")
		for _, ceiling := range []int{0, 17} {
			b := newBrief(r, briefFacts{}, BriefOptions{NewestOfferedMajor: ceiling})
			gap := provider != "self-managed" && ceiling == 0
			if b.Target.Support.Status != SupportSupported ||
				(b.TargetAvailability != "") != gap ||
				slices.Contains(b.Blockers.Unknown, "U7") != gap ||
				(gap && !strings.Contains(b.Checklist[0].Detail, "PostgreSQL 17")) {
				t.Errorf("%s ceiling=%d support=%s warning=%q gaps=%v", provider, ceiling,
					b.Target.Support.Status, b.TargetAvailability, b.Blockers.Unknown)
			}
		}
	}
}

// PG14/15 store real pre-rename role and routine settings. Newer servers
// exercise isolated catalog failures against an earlier version input.
func TestPG19EightEarlierRole(t *testing.T) {
	d := newDB(t, "")
	if d.major <= 15 {
		name := "prior_" + randomSuffix(t)
		role, db := pgx.Identifier{name}.Sanitize(), pgx.Identifier{d.name}.Sanitize()
		d.exec(t, "CREATE ROLE "+role+" NOLOGIN")
		t.Cleanup(func() { d.exec(t, "DROP ROLE "+role) })
		d.exec(t, "ALTER ROLE "+role+" IN DATABASE "+db+" SET force_parallel_mode=on",
			`CREATE FUNCTION public.old_mode() RETURNS int LANGUAGE sql
			SET force_parallel_mode=on AS 'SELECT 1'`)
		target := Target{Major: 16, Provider: "self-managed"}
		b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
		if err != nil || b.Settings == nil {
			t.Fatalf("earlier U6: %v", err)
		}
		c := b.Settings
		if c.Status != Warn || c.Total != 2 || len(c.Rows) != 2 ||
			!strings.Contains(fmt.Sprint(c.Rows), name) ||
			!strings.Contains(fmt.Sprint(c.Rows), "public.old_mode()") ||
			!strings.Contains(b.Checklist[0].Detail, "force_parallel_mode") ||
			strings.Contains(c.Reason, "PostgreSQL 19") {
			t.Errorf("expected two affected defaults on the earlier move: %+v", c)
		}
	}
	tx, in := currentCatalog(t, d)
	in.src.major, in.target = 15, Target{Major: 16, Method: PGUpgrade}
	want := Unknown
	if d.major <= 15 {
		want = Warn
	}
	for _, rel := range []string{"pg_catalog.pg_proc", "pg_catalog.pg_db_role_setting"} {
		c := expectPartial(t, d, tx, in, checks()[5], rel, want)
		if !c.Incomplete || (d.major <= 15 && c.Total != 1) {
			t.Errorf("lost independent evidence when %s failed: %+v", rel, c)
		}
	}
}
