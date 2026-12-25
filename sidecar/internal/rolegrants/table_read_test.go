package rolegrants

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Script has no mutable package state and is safe to call on independent snapshots.
func TestTableReadScopeAndRevoke(t *testing.T) {
	t.Parallel()
	x := TableRead{Role: "Sage-Reader", Version: 160002, Inherit: true, Missing: 2, Hidden: 1,
		NoSelect: []TableRef{{Schema: "My App", Name: "select", Owner: "jo", Usage: true},
			{Schema: "order", Name: "a\"b", Owner: "lee", Select: true}}}
	grant, revoke := x.Script(ScriptOptions{})
	for _, stmt := range []string{
		`GRANT SELECT ON TABLE "My App"."select" TO "Sage-Reader";`,
		`GRANT USAGE ON SCHEMA "order" TO "Sage-Reader";`,
	} {
		if !strings.Contains(grant, stmt) {
			t.Errorf("missing %q in %q", stmt, grant)
		}
	}
	if strings.Contains(grant, "ALL TABLES") || strings.Contains(grant, "BYPASSRLS") ||
		strings.Contains(grant, "pg_read_all_data") || !strings.Contains(grant, "row security") ||
		!strings.Contains(revoke, `REVOKE SELECT ON TABLE "My App"."select" FROM "Sage-Reader";`) ||
		strings.Contains(revoke, "a\"\"b") {
		t.Errorf("scope changed: %s / %s", grant, revoke)
	}
	server, undo := x.Script(ScriptOptions{ServerWide: true})
	if !strings.Contains(server, `GRANT pg_read_all_data TO "Sage-Reader" WITH INHERIT TRUE;`) ||
		!strings.Contains(undo, `REVOKE pg_read_all_data FROM "Sage-Reader";`) {
		t.Fatalf("%s / %s", server, undo)
	}
	x.Version = 150004
	x.Inherit = false
	old, _ := x.Script(ScriptOptions{ServerWide: true})
	if !strings.Contains(old, `ALTER ROLE "Sage-Reader" INHERIT;`) ||
		strings.Contains(old, "WITH INHERIT") {
		t.Fatalf("old syntax: %s", old)
	}
	x.Replica = true
	if g, r := x.Script(ScriptOptions{}); g != "" || r != "" {
		t.Errorf("replica grant: %s / %s", g, r)
	}
}

func TestTableReadCheckAndRLS(t *testing.T) {
	if _, err := CheckTableRead(context.Background(), nil); !errors.Is(err, ErrNoPool) {
		t.Fatal(err)
	}
	db, ctx := newGrantsDB(t)
	const setup = `ALTER TABLE "order".t ENABLE ROW LEVEL SECURITY;
 GRANT SELECT ON "order".t TO `
	if _, err := db.admin.Exec(ctx, setup+db.roleName); err != nil {
		t.Fatal(err)
	}
	before, err := CheckTableRead(ctx, db.role)
	if err != nil || before.Total != 3 || before.Missing != 1 || before.Hidden != 1 || before.Readable != 1 ||
		len(before.NeverStudied) != 1 || before.NeverStudied[0].Name != "owned" {
		t.Fatalf("first read: %+v / %v", before, err)
	}
	g, r := before.Script(ScriptOptions{})
	if _, err = db.admin.Exec(ctx, g); err != nil {
		t.Fatalf("grant: %v", err)
	}
	after, err := CheckTableRead(ctx, db.role)
	if err != nil || after.Readable != 2 || after.Missing != 0 || after.Hidden != 1 {
		t.Fatalf("%+v / %v", after, err)
	}
	if _, err = db.admin.Exec(ctx, r); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	again, err := CheckTableRead(ctx, db.role)
	if err != nil || again.Readable != 1 || again.Missing != 1 {
		t.Fatalf("%+v / %v", again, err)
	}
}

func TestTableReadRefusesTruncatedOrHazardousNames(t *testing.T) {
	x := TableRead{Role: "agent", Missing: 1001, NoSelect: []TableRef{{Schema: "db", Name: "a", Owner: "o"}}}
	if g, _ := x.Script(ScriptOptions{}); !strings.Contains(g, "1000") {
		t.Errorf("silent truncation %q", g)
	}
	x.NoSelect[0].Name = "a\n\\gexec"
	if g, r := x.Script(ScriptOptions{}); g != "" || r != "" {
		t.Errorf("unsafe: %q %q", g, r)
	}
}
