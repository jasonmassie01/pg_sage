//go:build cgo

package validation

import (
	"strings"
	"testing"
)

func TestParseValidation(t *testing.T) {
	for _, sql := range []string{
		"alter table sales.orders VALIDATE constraint paid;",
		" \n ALTER TABLE sales.orders\t VALIDATE CONSTRAINT paid \n",
		`ALTER TABLE "sales"."orders" VALIDATE CONSTRAINT "paid"`,
	} {
		t.Run(sql, func(t *testing.T) {
			t.Parallel()
			target, ok := Parse(sql)
			want := Target{"sales", "orders", "paid"}
			if !ok || target != want || target.Relation() != `"sales"."orders"` ||
				target.SQL() != `ALTER TABLE "sales"."orders" VALIDATE CONSTRAINT "paid"` {
				t.Fatalf("wrong target %+v, ok=%v", target, ok)
			}
		})
	}
}

func TestParseValidationBoundaries(t *testing.T) {
	prefix := "ALTER TABLE sales.orders VALIDATE CONSTRAINT "
	for _, n := range []int{0, 1, 63, 64, 1024} {
		if got, ok := Parse(prefix + strings.Repeat("x", n)); ok != (n > 0 && n < 64) ||
			(ok && len(got.Constraint) != n) {
			t.Errorf("length %d %+v: accepted=%t", n, got, ok)
		}
	}
	mixed, ok := Parse(`ALTER TABLE "In"."Table" VALIDATE CONSTRAINT "Required"`)
	if !ok || mixed != (Target{"In", "Table", "Required"}) {
		t.Fatalf("case changed: %+v", mixed)
	}
}

func TestParseValidationRefusal(t *testing.T) {
	q := "ALTER TABLE a.b VALIDATE CONSTRAINT c"
	for _, sql := range []string{
		"", " ", "DROP TABLE a.b", "not SQL", "SELECT 'VALIDATE CONSTRAINT c'",
		"ALTER TABLE a.b ADD CONSTRAINT c NOT NULL amount NOT VALID",
		"ALTER TABLE b VALIDATE CONSTRAINT c", "ALTER TABLE a.b.c VALIDATE CONSTRAINT c",
		"ALTER TABLE ONLY a.b VALIDATE CONSTRAINT c",
		"ALTER TABLE IF EXISTS a.b VALIDATE CONSTRAINT c",
		"ALTER TABLE a.b * VALIDATE CONSTRAINT c", "ALTER INDEX a.b VALIDATE CONSTRAINT c",
		q + ", VALIDATE CONSTRAINT d", q + "; SELECT 1", q + ";;", q + "\x00",
		"SELECT 1;" + q, q + " /*unclosed", q + "; DROP TABLE a.b",
		`ALTER TABLE "long name".b VALIDATE CONSTRAINT c`,
		`ALTER TABLE a."b"";x" VALIDATE CONSTRAINT c`,
	} {
		if k, ok := Parse(sql); ok || k != (Target{}) {
			t.Errorf("accepted unsupported input %q: %+v", sql, k)
		}
	}
}

func TestParseValidationEmbeddedQuoteAtLimit(t *testing.T) {
	for _, n := range []int{1, 62, 63} {
		good := "\"" + strings.Repeat("x", n) + "\""
		bad := good + "\"\""
		for i := range 3 {
			tokens := []string{good, good, good}
			sql := func() string {
				return "ALTER TABLE " + tokens[0] + "." + tokens[1] +
					" VALIDATE CONSTRAINT " + tokens[2]
			}
			got, ok := Parse(sql())
			if !ok || got.SQL() != sql() {
				t.Errorf("lost %d-byte name at %d, got %q", n, i, got.SQL())
			}
			tokens[i] = bad
			if target, ok := Parse(sql()); ok || target != (Target{}) {
				t.Errorf("truncated literal quote after %d bytes at %d", n, i)
			}
		}
	}
}
