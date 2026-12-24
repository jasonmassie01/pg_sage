package outcomes

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

// This conversion is pure and independent per row. The read integration suite
// exercises the actual SQL scan, including absent finding and plan fields.
func TestLedgerLinksKeepExactDecimalIDs(t *testing.T) {
	for _, id := range []int64{0, 1, 1<<53 - 1, 1 << 53, 1<<53 + 1, 1<<63 - 1} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			t.Parallel()
			row := Row{ActionID: id}
			if id > 0 {
				row.PlanID, row.FindingID = &id, &id
			}
			raw, err := json.Marshal(withPlanLinks(build(row, scanned{}, "db")))
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"plan_id", "action_id", "finding_id"} {
				number := strconv.FormatInt(id, 10)
				if id != 0 && string(wire[name]) != number {
					t.Errorf("wire %s lost %s", name, number)
				}
				expected := ""
				if id >= 1<<53 {
					expected = strconv.Quote(number)
				}
				if got := string(wire[name+"_text"]); got != expected {
					t.Errorf("%s_text=%s, want %s", name, got, expected)
				}
			}
		})
	}
}

func TestLedgerLinksStayOnExplicitPlanReads(t *testing.T) {
	p := outcomesDB(t, "ledger_exact")
	const first = int64(1<<53 + 1)
	for i, table := range []string{"sage.action_log", "sage.plan", "sage.findings"} {
		exec(t, p, `SELECT setval(pg_get_serial_sequence($1, 'id'), $2, false)`,
			table, first+int64(i))
	}
	actionID, planID := seedApprovedPlanStep(t, p)
	if actionID != first || planID != first+1 {
		t.Fatalf("fixture is not exercising large IDs: %d %d", actionID, planID)
	}
	for _, target := range []int64{0, planID, 0} {
		query := Query{Now: testNow, PlanID: target, Since: 24 * time.Hour}
		result, err := Read(t.Context(), p, "orders", query)
		if err != nil || len(result.Rows) != 1 {
			t.Fatalf("read %d: %+v, %v", target, result, err)
		}
		r := result.Rows[0]
		if r.ActionID != actionID || r.PlanID == nil || *r.PlanID != planID {
			t.Fatalf("lost the original IDs: %+v", r)
		}
		if target == 0 {
			if r.ActionIDText != "" || r.PlanIDText != "" || r.FindingIDText != "" {
				t.Fatalf("unexpected default response fields: %+v", r)
			}
		} else if r.ActionIDText != "9007199254740993" || r.PlanIDText != "9007199254740994" ||
			r.FindingIDText != "9007199254740995" {
			t.Fatalf("missing plan link: %+v", r)
		}
	}
}
