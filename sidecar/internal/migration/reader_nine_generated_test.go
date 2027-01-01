package migration

import "testing"

const nineGenerated = "CREATE TABLE app.generated_values(" +
	"id int, n double precision GENERATED ALWAYS AS "

// The classifier has no shared state. A missing expression and an unresolved
// name must not be admitted by virtue of parsing the surrounding CREATE TABLE.
func TestReaderNineGenerated(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		for _, kind := range []string{" VIRTUAL)", " STORED)", ")"} {
			for _, expr := range []string{
				"()", "(random())", "(id + random())", "(not_known(id))",
				"(missing + 1)", "(n + 1)", "((SELECT 1))", "(id / 0)",
			} {
				st := readerSafetyLast(t, nineGenerated+expr+kind, major)
				readerEightNoCopy(t, st)
			}
			st := readerSafetyLast(t, nineGenerated+"(id + 1)"+kind, major)
			want := parserAvailable && (major >= 18 || kind == " STORED)")
			if (st.Verdict == VerdictSafe) != want {
				t.Errorf("PG%d generated expression control: %+v", major, st)
			}
		}
	}
}

func TestReaderNineSequence(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		st := readerSafetyLast(t, "CREATE UNLOGGED SEQUENCE app.s", major)
		if (st.Verdict == VerdictSafe) != (major >= 15 && parserAvailable) {
			t.Errorf("PG%d unlogged sequence boundary: %+v", major, st)
		}
		if st := readerSafetyLast(t, "CREATE SEQUENCE app.s", major); st.Verdict != VerdictSafe {
			t.Errorf("PG%d ordinary sequence: %+v", major, st)
		}
	}
}

func TestReaderNineLiveGenerated(t *testing.T) {
	ctx, pool := readerEightPool(t)
	version, err := reviewVersion(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	kind := " VIRTUAL)"
	if version < 180000 {
		_, err := pool.Exec(ctx, nineGenerated+"(id + 1) VIRTUAL)")
		requireNineRejected(t, err, "42601")
		kind = " STORED)"
	}
	_, err = pool.Exec(ctx, nineGenerated+"(random())"+kind)
	requireNineRejected(t, err, "42P17")
	mustExecAll(t, ctx, pool, nineGenerated+"(id + 1)"+kind,
		"INSERT INTO app.generated_values(id) VALUES(41)")
	want := "u"
	_, err = pool.Exec(ctx, "CREATE UNLOGGED SEQUENCE app.s")
	if version < 150000 {
		// PG14 parses the persistence option but DefineSequence rejects it.
		requireNineRejected(t, err, "0A000")
		mustExecAll(t, ctx, pool, "CREATE SEQUENCE app.s")
		want = "p"
	} else if err != nil {
		t.Fatal(err)
	}
	var n float64
	var persistence string
	err = pool.QueryRow(ctx, "SELECT n, relpersistence::text FROM app.generated_values "+
		"CROSS JOIN pg_class WHERE oid='app.s'::regclass").Scan(&n, &persistence)
	if err != nil || n != 42 || persistence != want {
		t.Fatalf("generated value %v persistence %q error %v", n, persistence, err)
	}
}
