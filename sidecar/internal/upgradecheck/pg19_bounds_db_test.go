package upgradecheck

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// One isolated logical-WAL publisher. There are no subscriber connections,
// remote hosts or slot creation. Exercise real UPDATE and DELETE decisions.
func TestPG19BoundsDeferrablePrimaryKey(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	d.exec(t, `CREATE TABLE public.flex(id int PRIMARY KEY DEFERRABLE INITIALLY IMMEDIATE,
        body text)`,
		"CREATE TABLE public.solid(id int PRIMARY KEY, body text)",
		"CREATE TABLE public.whole(id int PRIMARY KEY DEFERRABLE, body text)",
		"ALTER TABLE public.whole REPLICA IDENTITY FULL",
		"INSERT INTO public.flex VALUES(1,'before')",
		"INSERT INTO public.solid VALUES(1,'before')",
		"INSERT INTO public.whole VALUES(1,'before')",
		`CREATE PUBLICATION local_checks FOR TABLE public.flex, public.solid, public.whole
        WITH (publish='update, delete')`)
	checkPublishedWrites(t, d, "flex", false)
	checkPublishedWrites(t, d, "solid", true)
	checkPublishedWrites(t, d, "whole", true)
	t.Run("default", func(t *testing.T) {
		tx, in := proofInput(t, d)
		for _, method := range []string{Logical, BlueGreen, PGUpgrade} {
			in.target.Method = method
			want := Block
			if method == PGUpgrade {
				want = Warn
			}
			c, err := checkIdentity(d.ctx, tx, in)
			if err != nil || c.Status != want || c.Total != 1 || len(c.Rows) != 1 ||
				c.Rows[0]["table"] != "public.flex" ||
				!strings.Contains(strings.ToLower(c.Reason), "deferrable") {
				t.Errorf("PG%d %s default needs an immediate index: %+v err=%v", d.major,
					method, c, err)
			}
		}
	})
	d.exec(t, "ALTER TABLE public.flex REPLICA IDENTITY FULL")
	checkPublishedWrites(t, d, "flex", true)
	tx, in := proofInput(t, d)
	in.target.Method = Logical
	if c, err := checkIdentity(d.ctx, tx, in); err != nil || c.Status != Pass || c.Total != 0 {
		t.Errorf("FULL remains usable without an immediate primary index: %+v %v", c, err)
	}
}

func checkPublishedWrites(t *testing.T, d liveDB, table string, usable bool) {
	t.Helper()
	name := pgx.Identifier{"public", table}.Sanitize()
	for _, stmt := range []string{"UPDATE " + name + " SET body='after' WHERE id=1",
		"DELETE FROM " + name + " WHERE id=1"} {
		result, err := d.pool.Exec(d.ctx, stmt)
		if !usable {
			if sqlState(err) != "55000" || !strings.Contains(err.Error(), "replica identity") {
				t.Fatalf("PG%d %s expected unusable identity, err=%v", d.major, stmt, err)
			}
		} else if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("PG%d %s affected %d rows, err=%v", d.major, stmt, result.RowsAffected(), err)
		}
	}
}

// Azure is an injected rule, not a cloud probe. The same-major member is
// a catalog control providing an actual matching extension version.
func TestPG19BoundsAzureExtensionCatalog(t *testing.T) {
	base := upgradeSlotServer(t)
	d, member := newDBOn(t, base, ""), newDBOn(t, base, "")
	d.exec(t, "CREATE EXTENSION hypopg")
	tx, in := currentCatalog(t, d)
	in.opts = Options{TargetDB: member.pool, TargetDatabase: member.name}
	for _, tc := range []struct {
		provider, method string
		want             Status
	}{
		{providerAzure, PGUpgrade, Block},
		{providerAzure, BlueGreen, Pass},
		{providerAzure, Logical, Pass},
		{pgversion.Community, PGUpgrade, Pass},
	} {
		in.target.Method, in.target.Provider = tc.method, tc.provider
		c, err := runOne(d.ctx, tx, check{"U2", "Extensions", checkExtensions}, in)
		if err != nil || c.Status != tc.want || c.Incomplete {
			t.Errorf("%s %s: U2=%+v err=%v", tc.provider, tc.method, c, err)
		}
		if tc.want == Block {
			assertHypopgRefusal(t, c, false)
		} else if c.Total != 0 || len(c.Rows) != 0 {
			t.Errorf("unexpected policy result for %s %s: %+v", tc.provider, tc.method, c)
		}
	}
	in.target = Target{Major: d.major, Provider: providerAzure, Method: PGUpgrade}
	in.opts = Options{}
	c, err := runOne(d.ctx, tx, check{"U2", "Extensions", checkExtensions}, in)
	if err != nil {
		t.Fatalf("no comparison member: %v", err)
	}
	assertHypopgRefusal(t, c, true)
}

func assertHypopgRefusal(t *testing.T, c Check, incomplete bool) {
	t.Helper()
	if c.Status != Block || c.Incomplete != incomplete || c.Total != 1 || len(c.Rows) != 1 ||
		c.Rows[0]["extension"] != "hypopg" || c.Rows[0]["installed_version"] == "" ||
		!strings.Contains(strings.ToLower(c.Reason), "azure") ||
		!strings.Contains(c.Reason, "hypopg") ||
		(incomplete && !strings.Contains(c.Reason, "target_database")) {
		t.Errorf("hypopg refusal and comparison gap must coexist: %+v", c)
	}
}

func TestPG19BoundsAzureDailyFinding(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	d.exec(t, "CREATE EXTENSION hypopg")
	m := NewMonitor(d.pool, MonitorOptions{Provider: func() string { return providerAzure },
		Due: func(int, time.Time) bool { return true }})
	found, err := m.Detect(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.major >= 19 {
		if len(found) != 0 {
			t.Fatalf("no newer target should be inferred: %+v", found)
		}
		return
	}
	b, err := BuildBrief(d.ctx, d.pool, Target{Major: 19, Provider: providerAzure}, BriefOptions{})
	if err != nil || b.Blockers.State != SectionUnknown || !hasBlocker(b, "hypopg") ||
		len(b.ExtensionPath.Items) != 1 || !b.ExtensionPath.Items[0].Blocker ||
		!strings.Contains(strings.ToLower(b.ExtensionPath.Items[0].Path), "azure") {
		t.Errorf("missing or inconsistent brief refusal: %+v %+v %v", b.Blockers, b.ExtensionPath, err)
	}
	n := 0
	for _, item := range found {
		if item.Detail["check"] != "U2" {
			continue
		}
		n++
		if item.Severity != "warning" || item.Detail["status"] != "block" ||
			item.Detail["incomplete"] != true || !strings.Contains(item.Recommendation, "hypopg") {
			t.Errorf("known provider refusal demoted or hidden in monitor: %+v", item)
		}
	}
	if n != 1 {
		t.Errorf("got %d U2 findings, expected one", n)
	}
}
