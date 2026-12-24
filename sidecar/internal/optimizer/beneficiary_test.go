package optimizer

import (
	"slices"
	"testing"
)

// Pure target selection and normalization. No database or shared state.
func TestNewIndexBeneficiaries(t *testing.T) {
	tc := TableContext{Queries: []QueryInfo{
		{QueryID: 42, Text: "/* note */ INSERT INTO t VALUES ($1)"},
		{QueryID: 2, Text: "SELECT * FROM t WHERE id=$1"},
		{QueryID: 3, Text: "DELETE FROM t WHERE id=$1"},
		{QueryID: 4, Text: "insert into t values ($1)"},
	}}
	if got := contextQueryIDs(tc); !slices.Equal(got, []int64{2, 3}) {
		t.Fatalf("targets=%v", got)
	}
}

func TestSameIndexIdea(t *testing.T) {
	const base = "CREATE INDEX CONCURRENTLY first ON public.orders (id) INCLUDE (a)"
	for sql, want := range map[string]bool{
		"CREATE INDEX b ON public.orders USING btree (id ASC) INCLUDE (a,b)": true,
		"CREATE INDEX b ON public.orders (id) WHERE id>0":                    false,
		"CREATE INDEX b ON other.orders (id)":                                false,
		"CREATE INDEX b ON public.orders (id DESC)":                          false,
		"CREATE INDEX b ON public.orders (other)":                            false,
	} {
		same, err := SameIndexIdea(base, sql)
		if err != nil || same != want {
			t.Errorf("same(%s)=%t %v", sql, same, err)
		}
	}
	if ok, err := SameIndexIdea(base, ""); err == nil || ok {
		t.Errorf("invalid comparison=%t %v", ok, err)
	}
}
