//go:build integration

package detectfixture

import (
	"slices"
	"testing"
)

// Plant has no arguments. Exercise the embedded SQL, expected data, absent objects
// and fixture isolation in real databases. Setup errors are fatal in the helper.
func TestPlantIsolatedDetectorContracts(t *testing.T) {
	first, a := Plant(t)
	second, b := Plant(t)
	if a.Duplicate["dup_b"] != "dup_a" || a.Covered["pre_a"] != "pre_ab" ||
		!slices.Contains(a.Missing, "fk_none") || !slices.Contains(a.Counter, "big_seq") {
		t.Fatalf("incomplete expected detections: %+v", a)
	}
	delete(a.Duplicate, "dup_b")
	if b.Duplicate["dup_b"] != "dup_a" {
		t.Fatal("expected findings leaked across fixtures")
	}
	ctx := t.Context()
	tag, err := first.Exec(ctx, "INSERT INTO customers(id,x) VALUES(20001,20001)")
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("first database boundary row: %v, %v", tag, err)
	}
	var count int
	var controls bool
	err = second.QueryRow(ctx, `SELECT count(*),
      to_regclass('dup_a') IS NOT NULL AND to_regclass('dup_b') IS NOT NULL
      AND to_regclass('pre_ab') IS NOT NULL AND to_regclass('absent_fixture') IS NULL
      AND max(id)=20000
      FROM customers`).Scan(&count, &controls)
	if err != nil || count != 20000 || !controls {
		t.Fatalf("second database has %d customers, controls=%t: %v", count, controls, err)
	}
}
