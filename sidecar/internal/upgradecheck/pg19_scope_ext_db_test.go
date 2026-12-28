package upgradecheck

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Return more installed names than the cap without altering system catalogs.
// PostgreSQL executes the actual projection, ordering and LIMIT on generated rows.
type extensionPopulation struct {
	pgx.Tx
	count int
}

func (q extensionPopulation) Query(ctx context.Context, sql string, args ...any) (
	pgx.Rows, error) {
	facts := fmt.Sprintf(`(SELECT CASE WHEN n=%d THEN 'hypopg' ELSE 'aaa'||n END extname,
          '1.2'::text extversion FROM generate_series(1,%d) n) e`, q.count, q.count)
	sql = strings.Replace(sql, "pg_catalog.pg_extension e", facts, 1)
	return q.Tx.Query(ctx, sql, args...)
}

func TestPG19ScopeExtensionOverflow(t *testing.T) {
	d := newDB(t, "")
	tx, in := currentCatalog(t, d)
	in.target = Target{Major: d.major, Method: PGUpgrade, Provider: providerAzure}
	for _, n := range []int{maxExtensions, maxExtensions + 1} {
		f := &briefFacts{}
		in.opts.brief = f
		c, err := checkExtensions(d.ctx, extensionPopulation{tx, n}, in)
		if err != nil {
			t.Fatal(err)
		}
		c.ID = "U2"
		r := truthReport(c, PGUpgrade)
		r.Target.Provider = providerAzure
		b := newBrief(r, *f, BriefOptions{})
		if c.Status != Block || !c.Incomplete || c.Total != n || len(c.Rows) != MaxRows ||
			len(b.ExtensionPath.Items) > maxExtensions || !hasBlocker(b, "hypopg") {
			t.Errorf("installed=%d U2=%s total=%d listed=%d, policy=%v",
				n, c.Status, c.Total, len(c.Rows), b.Blockers.Items)
		}
		if n > maxExtensions {
			for _, reason := range []string{c.Reason, b.ExtensionPath.Reason} {
				if !strings.Contains(reason, fmt.Sprint(n)) ||
					!strings.Contains(reason, fmt.Sprint(maxExtensions)) {
					t.Errorf("hidden extension tail (%d): %s", n, reason)
				}
			}
		}
	}
}

// A same-major member is a catalog control. An active alternate version needs
// reconciliation even when the member also offers the source version.
func TestPG19ScopeActiveExtension(t *testing.T) {
	d, member := newDB(t, ""), newDB(t, "")
	d.exec(t, "CREATE EXTENSION pg_trgm")
	member.exec(t, "CREATE EXTENSION pg_trgm VERSION '1.5'")
	tx, in := currentCatalog(t, d)
	in.opts = Options{TargetDB: member.pool, TargetDatabase: member.name, brief: &briefFacts{}}
	in.target.Method = Logical
	c, err := runOne(d.ctx, tx, checks()[1], in)
	if err != nil {
		t.Fatal(err)
	}
	b := newBrief(truthReport(c, Logical), *in.opts.brief, BriefOptions{})
	if len(b.ExtensionPath.Items) != 1 {
		t.Fatalf("missing comparison: %+v", b.ExtensionPath)
	}
	item := b.ExtensionPath.Items[0]
	if !slices.Contains(item.TargetVersions, item.InstalledVersion) ||
		item.InstalledVersion == "1.5" {
		t.Fatalf("fixture missing active mismatch: %+v", item)
	}
	if c.Status == Pass || !c.Incomplete || c.Total != 1 || len(c.Rows) != 1 ||
		c.Rows[0]["active_version"] != "1.5" ||
		!strings.Contains(strings.ToLower(c.Reason), "active") ||
		b.ExtensionPath.State != SectionUnknown || !strings.Contains(item.Path, "1.5") ||
		!strings.Contains(item.Path, item.InstalledVersion) ||
		!slices.Contains(b.Blockers.Unknown, "U2") {
		t.Errorf("offered version hid active mismatch: %+v %+v", c, b.ExtensionPath)
	}
	member.exec(t, "ALTER EXTENSION pg_trgm UPDATE")
	in.opts.brief = &briefFacts{}
	c, err = runOne(d.ctx, tx, checks()[1], in)
	if err != nil || c.Status != Pass || c.Total != 0 || len(c.Rows) != 0 {
		t.Errorf("aligned same-major comparison: %+v err=%v", c, err)
	}
}

func TestPG19ScopeMemberOnly(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE EXTENSION pg_trgm")
	member, name, major, cross := targetMember(t, d)
	if !cross {
		major = 19
	}
	target := Target{Major: major, Provider: "self-managed", Method: PGUpgrade}
	opt := Options{TargetDB: member, TargetDatabase: name}
	if d.major >= 19 {
		tx, in := currentCatalog(t, d)
		in.src.major, in.target, in.opts = 18, target, opt
		c, err := runOne(d.ctx, tx, checks()[1], in)
		if err != nil || c.Status == Pass || !c.Incomplete ||
			!strings.Contains(strings.ToLower(c.Reason), "comparison") {
			t.Errorf("catalog control lacks comparison scope: %+v %v", c, err)
		}
		return
	}
	r, err := Run(d.ctx, d.pool, target, opt)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{Options: opt})
	if err != nil {
		t.Fatal(err)
	}
	c := mustCheck(t, r, "U2")
	if c.Status == Pass || !slices.Contains(b.Blockers.Unknown, "U2") ||
		len(b.ExtensionPath.Items) != 1 {
		t.Fatalf("member alone certified a deployment: %+v %+v", c, b.ExtensionPath)
	}
	if !cross {
		if c.Status != Unknown || !strings.Contains(c.Reason, "not the target") {
			t.Fatalf("wrong major control: %+v", c)
		}
		return
	}
	item := b.ExtensionPath.Items[0]
	if !c.Incomplete || len(item.TargetVersions) == 0 ||
		!strings.Contains(strings.ToLower(c.Reason), "comparison") ||
		!strings.Contains(strings.ToLower(stepIndex(t, b, "extension_path").Detail), "deployment") {
		t.Errorf("missing comparison boundary: %+v %+v", c, b.ExtensionPath)
	}
}
