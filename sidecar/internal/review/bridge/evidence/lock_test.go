package evidence

import (
	"slices"
	"testing"
)

// Matching is stateless. Coordinator covers concurrency and lock races on PostgreSQL.
func TestLockTargetBindsDDLAndCatalogIdentity(t *testing.T) {
	l := &LockedIndex{
		Target: "public.orders", Name: "o_ix", TableOID: 9, FindingID: "3",
		Keys: []KeyAttribute{{Name: "account", Number: 3, TypeOID: 23}},
	}
	base := IndexAdvice{Target: l.Target, TableOID: 9, FindingID: "3",
		SQL: "CREATE INDEX CONCURRENTLY o_ix ON public.orders (account)"}
	for _, tc := range []struct {
		name string
		edit func(a *IndexAdvice)
	}{
		{"missing", func(a *IndexAdvice) { a.SQL = "" }},
		{"invalid", func(a *IndexAdvice) { a.SQL += "; SELECT 1" }},
		{"different table", func(a *IndexAdvice) { a.Target = "public.receipts" }},
		{"new finding", func(a *IndexAdvice) { a.FindingID = "4" }},
		{"new table", func(a *IndexAdvice) { a.TableOID = 10 }},
		{"new type", func(a *IndexAdvice) { a.KeyAttributes[0].TypeOID++ }},
		{"key mismatch", func(a *IndexAdvice) { a.KeyAttributes[0].Name = "acct" }},
		{"SQL target", func(a *IndexAdvice) {
			a.SQL = "CREATE INDEX CONCURRENTLY o_ix ON public.items (account)"
		}},
		{"SQL key", func(a *IndexAdvice) {
			a.SQL = "CREATE INDEX CONCURRENTLY o_ix ON public.orders (ship_to)"
		}},
		{"SQL name", func(a *IndexAdvice) {
			a.SQL = "CREATE INDEX CONCURRENTLY j_ix ON public.orders (account)"
		}},
	} {
		a := base
		a.KeyAttributes = slices.Clone(l.Keys)
		p := &Pilot{Proposal: &a, AdvisoryOnly: true, Status: "proposed"}
		if !l.Matches(p) {
			t.Fatal("missed a fresh equivalent proposal")
		}
		tc.edit(&a)
		if l.Matches(p) {
			t.Errorf("accepted %s", tc.name)
		}
	}
}

func TestLockRefusalsCannotGrantAuthority(t *testing.T) {
	l := &LockedIndex{
		Target: "public.orders", Name: "o_ix", TableOID: 9, FindingID: "3",
		Keys: []KeyAttribute{{Name: "account", Number: 3, TypeOID: 23}},
	}
	x := *l
	p := &Pilot{AdvisoryOnly: true, Status: "observe", Decision: lockBlocked, Conflict: &x}
	if !l.Matches(p) || l.Matches(nil) || (&LockedIndex{}).Matches(p) ||
		(*LockedIndex)(nil).Matches(p) {
		t.Fatal("null or empty target accepted or matching target lost")
	}
	x.Name = "new_ix"
	if l.Matches(p) {
		t.Fatal("renamed target accepted")
	}
	x = *l
	p.AdvisoryOnly = false
	if l.Matches(p) {
		t.Fatal("non-advisory pilot accepted")
	}
	p.AdvisoryOnly = true
	p.Proposal = &IndexAdvice{}
	if l.Matches(p) {
		t.Fatal("ambiguous proposal accepted")
	}
}
