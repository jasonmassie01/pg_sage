package workpack

import (
	"encoding/json"
	"strings"
	"testing"
)

// No concurrency test: ForModel reads only the pack and the key.

// format_type schema-qualifies a type outside the search path, and a plan
// shape keeps its CTE and function names: none of them may reach a hashed
// tier as written, while built-in types keep their spelling.
func TestForModel_HashIdentifiersHidesTypeAndPlanNames(t *testing.T) {
	cat := fixtureCatalog()
	sc := cat[fileSchema].(Schema)
	cols := []ColumnFact{{Name: "state", Type: "billing.invoice_state"},
		{Name: "mood", Type: "order_mood[]"},
		{Name: "label", Type: `"Billing"."Label Kind"`},
		{Name: "at", Type: "timestamp(3) with time zone"},
		{Name: "code", Type: "character varying(32)[]"},
		{Name: "amount", Type: "numeric(10,2)"},
		{Name: "flag", Type: `"char"`},
		{Name: "embedding", Type: "vector(1536)"}}
	sc.Tables[0].Columns = append(sc.Tables[0].Columns, cols...)
	cat[fileSchema] = sc
	plans := cat[filePlans].(Plans)
	plans.Plans[0].Shape = map[string]any{"Node Type": "CTE Scan", "CTE Name": "vip_customers",
		"Plans": []any{
			map[string]any{"Node Type": "Function Scan", "Function Name": "customer_tax_ids",
				"Parent Relationship": "InitPlan", "Subplan Name": "CTE vip_customers"}}}
	cat[filePlans] = plans
	w := fourWeeks()
	m := hashed(t, withSections(t, mustAssemble(t, synthRequest(w), synthHistory(w)), cat))
	all := string(tierBytes(m))
	for _, name := range []string{"billing", "Billing", "invoice_state", "order_mood",
		"Label Kind", "vip_customers", "customer_tax_ids"} {
		if strings.Contains(all, name) {
			t.Errorf("the hashed tier still names %q", name)
		}
	}
	var got Schema
	if err := json.Unmarshal(m.File(fileSchema), &got); err != nil {
		t.Fatal(err)
	}
	types := map[string]bool{}
	for _, c := range got.Tables[0].Columns {
		types[c.Type] = true
	}
	for _, want := range []string{"bigint", "text", "?.?", "?[]", "timestamp(3) with time zone",
		"character varying(32)[]", "numeric(10,2)", `"char"`, "vector(1536)"} {
		if !types[want] {
			t.Errorf("no column of type %q in the hashed tier: %v", want, types)
		}
	}
	if !strings.Contains(all, "CTE t_") {
		t.Errorf("the subplan lost its CTE pseudonym: %s", m.File(filePlans))
	}
}
