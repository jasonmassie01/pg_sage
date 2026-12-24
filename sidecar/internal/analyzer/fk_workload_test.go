package analyzer

import (
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// No shared resources. Real execution is covered by the executor fixture.
func TestFKWorkloadTargets(t *testing.T) {
	snap := &collector.Snapshot{
		Tables: []collector.TableStats{{SchemaName: "public", RelName: "order_items"},
			{SchemaName: "public", RelName: "orders"}, {SchemaName: "other", RelName: "order_items"}},
		ForeignKeys: []collector.ForeignKey{{Schema: "public", TableName: "order_items",
			RefSchema: "public", ReferencedTable: "orders", Columns: []string{"order_id"}}},
	}
	for _, test := range []struct {
		text string
		id   int64
	}{
		{"SELECT * FROM order_items WHERE order_id=$1", 17},
		{"SELECT id FROM public.order_items i WHERE i.order_id=$2", 21},
		{"DELETE FROM orders WHERE id=$1", 9},
		{"DELETE FROM public.orders WHERE id=$2", 9},
		{"SELECT * FROM order_items WHERE id=$1 AND note='order_id'", 400},
		{"SELECT * FROM order_items WHERE id=$1 /* order_id */", 401},
		{"SELECT * FROM order_items WHERE other_order_id=$1", 402},
		{"SELECT * FROM other.order_items WHERE order_id=$1", 403},
		{"SELECT * FROM orders WHERE id=$1", 404},
		{"INSERT INTO order_items(order_id) VALUES($1)", 405},
		{"SELECT order_id FROM order_items WHERE id=$1", 406},
		{"SELECT * FROM order_items WHERE order_id=$1", 0},
	} {
		snap.Queries = append(snap.Queries, collector.QueryStats{QueryID: test.id, Query: test.text})
	}
	for _, want := range [][]int64{{9, 17, 21}, {}} {
		got := ruleMissingFKIndexes(snap, nil, nil, nil)
		if len(got) != 1 {
			t.Fatalf("findings=%v", got)
		}
		d := got[0].Detail
		ids, ok := d["queryids"].([]int64)
		if !ok || ids == nil || !slices.Equal(ids, want) || d["purpose"] != "foreign_key" ||
			d["table"] != "public.order_items" {
			t.Fatalf("detail=%v want ids=%v", d, want)
		}
		snap.Queries = nil
	}
}
