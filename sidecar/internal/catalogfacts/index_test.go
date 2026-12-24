package catalogfacts

import "testing"

// These pure comparisons use no external or shared state. Integration runs through
// both catalog readers in the detector fixture.
func TestOrderProof(t *testing.T) {
	a := Index{Names: []string{"c", "d"}, Options: []int16{0, 0},
		Classes: []uint32{1, 2}, Collations: []uint32{0, 1}, Keys: 2, AM: "btree"}
	for _, tc := range []struct {
		order []int16
		equal bool
	}{{nil, false}, {[]int16{0}, false}, {[]int16{0, 3}, false},
		{[]int16{3, 3}, true}, {[]int16{3, 0}, false}, {[]int16{0, 0}, true}} {
		b := a
		b.Options = tc.order
		if SameIndex(a, b) != tc.equal || Covers(a, b) != tc.equal {
			t.Errorf("order %v want %t", tc.order, tc.equal)
		}
	}
	b := a
	b.Collations = []uint32{0, 2}
	if SameIndex(a, b) || Covers(a, b) {
		t.Error("other collation covered")
	}
	b = a
	b.Names = []string{"c", "d", "note"}
	if !Covers(b, a) || Covers(a, b) || SameIndex(a, b) {
		t.Error("INCLUDE only covers in one direction")
	}
}
func TestFKProof(t *testing.T) {
	for _, tc := range []struct {
		am, predicate string
		columns       []string
		want          bool
	}{
		{"btree", "", []string{"b", "a"}, true},
		{"hash", "", []string{"a", "b"}, false},
		{"brin", "", []string{"b", "a"}, false},
		{"btree", "", []string{"b", "b"}, false},
		{"btree", "", nil, false},
		{"btree", "(a IS NOT NULL)", []string{"a", "b"}, true},
		{"btree", "(other IS NOT NULL)", []string{"a", "b"}, false},
		{"btree", "(gone IS NULL)", []string{"a", "b"}, false},
		{"btree", "(a IS NOT NULL) OR b", []string{"a", "b"}, false},
	} {
		if SupportsFK(tc.am, tc.predicate, tc.columns, []string{"a", "b"}) != tc.want {
			t.Errorf("FK case %+v", tc)
		}
	}
	if !SupportsFK("btree", `("Name here" IS NOT NULL)`, []string{"Name here"},
		[]string{"Name here"}) {
		t.Error("quoted key")
	}
}
func TestKeeperOrder(t *testing.T) {
	a, b := Rank{OID: 2}, Rank{OID: 1}
	if Compare(a, b) <= 0 || Compare(b, a) >= 0 || Compare(a, a) != 0 {
		t.Error("OID order")
	}
	a.Protected = true
	if Compare(a, b) >= 0 {
		t.Error("protected index ranked below ordinary copy")
	}
}

func TestStrictCover(t *testing.T) {
	a := Index{Names: []string{"k"}, Keys: 1, AM: "btree", Options: []int16{0},
		Classes: []uint32{4}, Collations: []uint32{0}, Predicate: "(gone IS NULL)"}
	for _, tc := range []struct {
		pred string
		want bool
	}{
		{"((gone IS NULL) AND (id > 0))", true},
		{"((id > 0) AND (gone IS NULL))", true},
		{"(gone IS NULL)", false},
		{"((gone IS NULL) OR (id > 0))", false},
		{"((gone IS NOT NULL) AND (id > 0))", false},
		{"(gone IS NULL) AND (id > 0 OR id = 1)", false},
		{"((gone IS NULL) AND (v = 'AND (gone IS NULL)'))", false},
		{"", false},
	} {
		b := a
		b.Predicate = tc.pred
		if StrictCover(a, b) != tc.want || StrictCover(b, a) {
			t.Errorf("predicate %q", tc.pred)
		}
	}
	b := a
	b.Names = []string{"k", "text"}
	if !StrictCover(b, a) || StrictCover(a, b) {
		t.Error("include coverage")
	}
	b.Unique = true
	a.Unique = true
	if StrictCover(b, a) {
		t.Error("offered unique subset")
	}
	b = a
	b.Deferred = true
	if SafeDuplicate(a, b) {
		t.Error("differently deferred uniqueness")
	}
	b = a
	b.NullsNotDistinct = true
	if SafeDuplicate(a, b) {
		t.Error("different uniqueness for null keys")
	}
	if !SafeDuplicate(a, a) {
		t.Error("matching rule absent")
	}
	b = a
	b.Protected = true
	if SafeDuplicate(a, b) {
		t.Error("offered removal of a pinned unique index")
	}
}

func TestForeignKeyAccessMethod(t *testing.T) {
	for _, tc := range []struct {
		method string
		count  int
		want   bool
	}{
		{"btree", 2, true}, {"btree", 0, false}, {"hash", 1, true}, {"hash", 2, false},
		{"hash", -1, false}, {"brin", 1, false}, {"", 1, false},
	} {
		if FKAccessMethod(tc.method, tc.count) != tc.want {
			t.Errorf("access method %+v", tc)
		}
	}
}
