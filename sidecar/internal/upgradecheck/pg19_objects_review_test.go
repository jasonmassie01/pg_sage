package upgradecheck

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// Keep a real session alive throughout the read. Only the temporary
// definition disappears when the owner session ends. Unlogged indexes remain.
func TestPG19ObjectsPersistence(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	d.exec(t, "CREATE EXTENSION btree_gist")
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_, err = conn.Exec(d.ctx, `CREATE TEMP TABLE work(a inet);
		CREATE INDEX temporary_work ON work USING gist(a)`)
	if err != nil {
		t.Fatal(err)
	}
	requireObjects(t, d, Pass, 0)
	d.exec(t, "CREATE UNLOGGED TABLE persistent_work(a inet)",
		"CREATE INDEX lasting_work ON persistent_work USING gist(a)")
	requireObjects(t, d, Block, 1, "inet_ops")
	c := mustCheck(t, objectReport(t, d, Target{Major: 19}), objects19Key)
	if c.Rows[0]["object"] != "public.lasting_work" {
		t.Fatalf("wrong network key: %+v", c)
	}
}

func TestPG19ObjectsChangedExample(t *testing.T) {
	t.Parallel()
	r := truthReport(Check{}, PGUpgrade)
	if _, ok := r.Check(objects19Key); ok {
		t.Fatal("missing prior evidence was treated as a completed run")
	}
	r.PG19Objects = &Check{ID: objects19Key, Title: "Object conflicts", Reason: "Rebuild.",
		Status: Block, Total: 1, Totals: map[string]int{"btree_gist": 1},
		Rows: []Row{{"kind": "btree_gist", "object": "public.routes_old"}}}
	if got, ok := r.Check(objects19Key); !ok || !reflect.DeepEqual(got, *r.PG19Objects) {
		t.Errorf("missing public check value: %+v", got)
	}
	before := newBrief(r, briefFacts{}, BriefOptions{})
	verifyBriefObjects(t, before, r.PG19Objects)
	r.PG19Objects.Rows[0]["object"] = "public.routes_new"
	after := newBrief(r, briefFacts{}, BriefOptions{})
	if before.Hash == "" || before.Hash == after.Hash {
		t.Fatalf("unchanged count hid a new affected object: %s", before.Hash)
	}
	verifyBriefObjects(t, after, r.PG19Objects)
}

func verifyBriefObjects(t *testing.T, b Brief, expected *Check) {
	t.Helper()
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Objects *Check `json:"pg19_objects"`
	}
	if err := json.Unmarshal(encoded, &view); err != nil ||
		!reflect.DeepEqual(view.Objects, expected) {
		t.Errorf("brief evidence: %+v want %+v (%v)", view.Objects, expected, err)
	}
}

func TestPG19ObjectsFailedRead(t *testing.T) {
	d, ok := objectSource(t)
	if !ok {
		return
	}
	d.exec(t, toBytes)
	tx, in := proofInput(t, d)
	for _, failure := range []string{network19SQL, casts19SQL} {
		c := objects19(d.ctx, missingCatalog{tx, failure}, in)
		known := failure == network19SQL
		if c == nil || !c.Incomplete || c.SQLState != "42P01" ||
			(c.Status == Block) != known || (c.Total == 1) != known {
			t.Fatalf("wrong evidence after missing catalog: %+v", c)
		}
		r := truthReport(Check{}, PGUpgrade)
		r.PG19Objects = c
		b := newBrief(r, briefFacts{}, BriefOptions{})
		if !slices.Contains(b.Blockers.Unknown, objects19Key) ||
			(len(b.Blockers.Items) == 1) != known {
			t.Errorf("lost partial or confirmed evidence: %+v", b.Blockers)
		}
		verifyBriefObjects(t, b, c)
	}
	var intact int
	if err := tx.QueryRow(d.ctx, "SELECT 7").Scan(&intact); err != nil || intact != 7 {
		t.Fatalf("lost source snapshot: %d %v", intact, err)
	}
}
