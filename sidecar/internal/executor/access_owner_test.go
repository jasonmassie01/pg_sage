package executor

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const indexOfferSQL = `CREATE INDEX CONCURRENTLY "vp_review_idx" ON "public"."vp_item" ("a");`

func TestDedicatedOwnerScope(t *testing.T) {
	t.Parallel()
	f := accessFacts{role: "agent", owner: "admin", schema: "public", table: "vp_item",
		version: 170000, unsafeOwner: true}
	target := effectTarget{Kind: "index", TableOID: 12345, DatabaseOID: 777}
	if _, ok := eligibleIndexOwner(indexOfferSQL, target, f); !ok {
		t.Fatal("explicit ordinary concurrent build should be reviewed")
	}
	for _, q := range []string{"", "CREATE INDEX idx ON public.vp_item(a)",
		"CREATE INDEX CONCURRENTLY idx ON vp_item(a)",
		"CREATE INDEX CONCURRENTLY idx ON public.other(a)",
		"CREATE INDEX CONCURRENTLY idx ON shop.vp_item(a)", indexOfferSQL + " DROP TABLE app;"} {
		if _, ok := eligibleIndexOwner(q, target, f); ok {
			t.Errorf("accepted %q", q)
		}
	}
	for _, name := range []string{"", "evil'", "a\nb", "$pgsage$", "app;", "x--", "pg_test",
		"app\x00", strings.Repeat("a", 64)} {
		f.role = name
		if _, ok := eligibleIndexOwner(indexOfferSQL, target, f); ok {
			t.Errorf("role %q", name)
		}
	}
	f.role = "agent"
	for version, want := range map[int]bool{0: false, 130023: false, 140000: true,
		180006: true, 190000: true, 199999: true, 200000: false} {
		f.version = version
		if _, ok := eligibleIndexOwner(indexOfferSQL, target, f); ok != want {
			t.Errorf("version %d eligible = %v, want %v", version, ok, want)
		}
	}
	f.version = 170000
	for _, bad := range []effectTarget{{}, {Kind: "index", TableOID: 12345},
		{Kind: "index", TableOID: 12345, DatabaseOID: 777, Present: true}} {
		if _, ok := eligibleIndexOwner(indexOfferSQL, bad, f); ok {
			t.Errorf("target %+v", bad)
		}
	}
}

func TestDedicatedOwnerTransaction(t *testing.T) {
	admin, ctx := requireDB(t)
	table := vpTable(t, ctx, admin, "vp_item")
	act, actor := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("item"))
	e := stuckExecutor(t, admin)
	e.WithPermission(permission.NewStore(admin, admin, "shop", ""))
	e.WithActionPool(act)
	if _, err := admin.Exec(ctx, "ALTER TABLE "+table+" ADD COLUMN rownum serial"); err != nil {
		t.Fatal(err)
	}
	got := e.ReviewAccess(ctx, indexOfferSQL)
	if got == nil || got.Code != "missing_privilege" || got.Script == "" || got.TakeBack == "" ||
		!strings.Contains(got.Fix, "dropping") || !strings.Contains(got.Fix, "sequence") {
		t.Fatalf("review: %+v", got)
	}
	if _, err := act.Exec(ctx, "CREATE INDEX vp_no_access ON "+table+"(a)"); err == nil {
		t.Fatal("review changed access")
	}
	assertOwnerDrift(t, ctx, admin, actor, table, got)
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	assertOwnerGrant(t, ctx, tx, actor, *got)
	if _, err = admin.Exec(ctx, "ALTER TABLE "+table+" ENABLE ROW LEVEL SECURITY"); err != nil {
		t.Fatal(err)
	}
	if r := e.ReviewAccess(ctx, indexOfferSQL); r == nil || r.Script != "" {
		t.Fatalf("RLS access: %+v", r)
	}
}

func assertOwnerDrift(t *testing.T, ctx context.Context, admin *pgxpool.Pool,
	actor, table string, got *AccessReport) {
	t.Helper()
	q := pgx.Identifier{actor}.Sanitize()
	delegate := pgx.Identifier{vpRoleName("delegate")}.Sanitize()
	for _, mutation := range []string{
		"ALTER ROLE " + q + " NOLOGIN",
		"CREATE ROLE " + delegate + " NOLOGIN; GRANT " + q + " TO " + delegate,
		"ALTER TABLE " + table + " OWNER TO " + q,
		"ALTER TABLE " + table + " ENABLE ROW LEVEL SECURITY",
		"CREATE TABLE public.vp_item_child () INHERITS (" + table + ")",
		"ALTER TABLE " + table + " RENAME TO vp_old; CREATE TABLE " + table + "(a int)"} {
		t.Run(mutation, func(t *testing.T) {
			tx, err := admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err = tx.Exec(ctx, mutation); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, ownerScriptBody(got.Script)); err == nil ||
				!strings.Contains(err.Error(), "scope changed") {
				t.Fatalf("stale access: %v", err)
			}
		})
	}
}

func ownerScriptBody(s string) string {
	return strings.TrimSuffix(strings.TrimPrefix(s, "BEGIN;\n"), "\nCOMMIT;")
}

func assertOwnerGrant(t *testing.T, ctx context.Context, tx pgx.Tx, actor string, r AccessReport) {
	t.Helper()
	if _, err := tx.Exec(ctx, ownerScriptBody(r.Script)); err != nil {
		t.Fatal(err)
	}
	var owner string
	var inherited, admin bool
	const rights = `SELECT o.rolname, pg_catalog.pg_has_role($1::name,o.oid,'USAGE'),
   EXISTS(SELECT FROM pg_catalog.pg_roles b WHERE b.rolsuper
   AND pg_catalog.pg_has_role($1::name,b.oid,'MEMBER'))
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles o ON o.oid=c.relowner
  WHERE c.oid='public.vp_item'::regclass AND NOT o.rolcanlogin AND NOT o.rolsuper`
	if err := tx.QueryRow(ctx, rights, actor).Scan(&owner, &inherited, &admin); err != nil ||
		!strings.HasPrefix(owner, "pgsage_idx_") || !inherited || admin {
		t.Fatalf("owner=%s inherited=%v admin=%v: %v", owner, inherited, admin, err)
	}
	var setAllowed bool
	if err := tx.QueryRow(ctx, `SELECT CASE WHEN current_setting('server_version_num')::int>=160000
 THEN pg_has_role($1::name,$2::name,'SET') ELSE false END`, actor, owner).
		Scan(&setAllowed); err != nil || setAllowed {
		t.Fatalf("unexpected role switch %v: %v", setAllowed, err)
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{actor}.Sanitize()+
		"; CREATE INDEX vp_probe ON public.vp_item (a); RESET ROLE"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, ownerScriptBody(r.TakeBack)); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, rights, actor).Scan(&owner, &inherited, &admin); err != nil ||
		inherited || admin {
		t.Fatalf("undo owner=%s inherited=%v admin=%v: %v", owner, inherited, admin, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}
