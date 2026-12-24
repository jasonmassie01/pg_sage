package firstlook

import "testing"

// Pure snapshot, no shared state. SQL read covered in the detector fixture.
func TestCatalogDirection(t *testing.T) {
	a := Index{OID: 7, TableOID: 99, Name: "a", Schema: "app", Table: "t",
		Columns: []int16{1, 2}, KeyColumns: 2, AccessMethod: "btree",
		Valid: true, Ready: true, OpClasses: []uint32{2, 2}, Collations: []uint32{0, 0},
		Options: []int16{0, 0}}
	b := a
	b.OID, b.Name, b.Options = 8, "b", []int16{0, 3}
	if items, _ := DuplicateIndexes([]Index{a, b}); len(items) != 0 {
		t.Errorf("distinct ordering treated as copies: %v", items)
	}
	b.Options = []int16{3, 3}
	items, _ := DuplicateIndexes([]Index{a, b})
	if len(items) != 1 || items[0].Object != "app.b" {
		t.Errorf("wrong victim: %v", items)
	}
	b.ReplicaIdentity = true
	items, _ = DuplicateIndexes([]Index{a, b})
	if len(items) != 1 || items[0].Object != "app.a" {
		t.Errorf("replica identity lost: %v", items)
	}
}
