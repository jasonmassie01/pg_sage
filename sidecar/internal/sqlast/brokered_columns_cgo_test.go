//go:build cgo

package sqlast

import (
	"reflect"
	"testing"
)

// Parsing is stateless. Database behavior is covered by the broker fixtures.
func TestDescribeOutputScopes(t *testing.T) {
	t.Parallel()
	r, err := InspectBrokeredRead("select 1, count(*), id % 2, max(n) from t join u using(id)")
	want := [][]string{{}, {}, {"id"}, {"n"}}
	if err != nil || !reflect.DeepEqual(r.OutputRefs, want) ||
		!reflect.DeepEqual(r.UsingColumns, []string{"id"}) || r.ColumnAliases || r.NaturalJoin {
		t.Fatalf("column sets = %+v, %v", r, err)
	}
	for _, sql := range []string{"select * from t", "select p from t p",
		"select row_to_json(p) from t p", "select row_to_json(p.*) from t p",
		"select a from t union select a from u"} {
		r, err := InspectBrokeredRead(sql)
		if err != nil || r.OutputRefs != nil {
			t.Fatalf("%s needs strict classification: %+v %v", sql, r, err)
		}
	}
	r, err = InspectBrokeredRead("select count(*) from t as p(a,b) natural join u")
	if err != nil || !r.NaturalJoin || !r.ColumnAliases {
		t.Fatalf("join flags: %+v %v", r, err)
	}
}
