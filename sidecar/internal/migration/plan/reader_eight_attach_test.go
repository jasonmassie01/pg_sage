package plan

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/migration"
)

// The reader is intentionally given only the attachment. A preceding proof
// belongs to the complete plan and cannot be assumed for copied SQL.
func TestReaderEightKeyAttachment(t *testing.T) {
	t.Parallel()
	for v := 140000; v <= 190000; v += 10000 {
		f := pkFacts()
		f.ServerVersion = v
		p := mustSwap(t, f, intReq())
		build := stepByName(t, p, "build_unique_index")
		set := stepByName(t, p, "set_not_null")
		attach := stepByName(t, p, "attach_primary_key")
		if build.InTransaction || !build.RequiresTopLevel ||
			!set.InTransaction || !attach.InTransaction ||
			set.SQL != `ALTER TABLE "public"."orders" ALTER COLUMN "id" SET NOT NULL` {
			t.Fatalf("%d: wrong proof or transaction boundary: %+v %+v %+v", v, build, set, attach)
		}
		names := stepNames(p)
		prev := -1
		for _, name := range []string{"validate_not_null_proof", "build_unique_index",
			"begin", "rename_new_column", "set_not_null", "drop_not_null_proof",
			"attach_primary_key", "commit"} {
			i := slices.Index(names, name)
			if i <= prev {
				t.Fatalf("%d: missing or misordered %s in %v", v, name, names)
			}
			prev = i
		}
		const rule = "ddl_primary_key_null_scan"
		if !attach.Known || !slices.Equal(attach.Rules, []string{rule}) ||
			attach.LockLevel != "ACCESS EXCLUSIVE" {
			t.Errorf("%d: lost possible null scan when attached alone: %+v", v, attach)
		}
		checkReaderEightAttachment(t, v, attach.SQL, rule)
		unique := strings.Replace(attach.SQL, "PRIMARY KEY", "UNIQUE", 1)
		checkReaderEightAttachment(t, v, unique, "ddl_alter_table_lock")
	}
}

func checkReaderEightAttachment(t *testing.T, version int, sql, want string) {
	t.Helper()
	r, err := migration.ClassifyStatements(context.Background(), nil,
		"SET lock_timeout=250;"+sql, version)
	if err != nil || r.Untokenizable || r.Unrecognized() != 0 || len(r.Statements) != 2 {
		t.Fatalf("%d: cannot classify %q: %+v %v", version, sql, r, err)
	}
	cs := r.Statements[1].Classifications
	if len(cs) != 1 || cs[0].RuleID != want || cs[0].LockLevel != "ACCESS EXCLUSIVE" ||
		cs[0].SchemaName != "public" || cs[0].TableName != "orders" || cs[0].RequiresRewrite {
		t.Errorf("%d: %q: expected %s on public.orders, got %+v", version, sql, want, cs)
	}
}

// Separate reads of the column and the key can straddle another schema change.
// Do not promise a metadata-only cutover when the key lacks a nullability proof.
func TestReaderEightKeyConflictingFacts(t *testing.T) {
	t.Parallel()
	f := pkFacts()
	f.Column.NotNull = false
	refuse(t, f, intReq(), "NOT NULL")
}
