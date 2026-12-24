//go:build integration

package analyzer_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/firstlook"
	"github.com/pg-sage/sidecar/internal/testsupport/detectfixture"
)

// The catalog is private. Concurrent drop arbitration belongs to executor's
// two-copy race tests. Here each reader must see the identical unchanged catalog.
func TestDetectionContract(t *testing.T) {
	db, want := detectfixture.Plant(t)
	first := firstCatalog(t, db)
	got, actions := recurringCatalog(t, db, want)
	expected := fixtureRows(want)
	for name, seen := range map[string][]string{"first": first, "recurring": got} {
		slices.Sort(seen)
		if !slices.Equal(seen, expected) {
			t.Fatalf("%s\n got %q\nwant %q", name, seen, expected)
		}
	}
	for _, sql := range actions {
		if _, err := db.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	next := firstCatalog(t, db)
	for _, row := range next {
		if strings.Contains(row, "fk ") && row != "fk parted" {
			t.Errorf("missing support after changes: %s", row)
		}
		if strings.HasPrefix(row, "drop ") && !strings.HasPrefix(row, "drop tri_b ") {
			t.Errorf("unexpected second-wave removal: %s", row)
		}
	}
}

func fixtureRows(w detectfixture.Expected) []string {
	var rows []string
	for kind, pairs := range map[string]map[string]string{"drop": w.Duplicate, "review": w.Covered} {
		for x, y := range pairs {
			rows = append(rows, fmt.Sprintf("%s %s %s DROP INDEX CONCURRENTLY public.%s;", kind, x, y, x))
		}
	}
	for _, x := range w.Missing {
		if x == "parted" {
			rows = append(rows, "fk parted")
			continue
		}
		rows = append(rows, fmt.Sprintf("fk %s CREATE INDEX CONCURRENTLY "+
			"%s_customer_id_fk_idx ON public.%s (customer_id);", x, x, x))
	}
	for _, x := range w.Counter {
		rows = append(rows, "counter "+x)
	}
	slices.Sort(rows)
	return rows
}

// The fixture owns plain, unquoted lower-case identifiers exclusively.
func plainFixture(sql string) string { return strings.ReplaceAll(sql, "\"", "") }

func firstCatalog(t *testing.T, db *pgxpool.Pool) []string {
	r, err := firstlook.Run(t.Context(), db, firstlook.Options{Thresholds: firstlook.DetectorThresholds()})
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, x := range r.Items {
		object := strings.TrimPrefix(x.Object, "public.")
		switch x.Rule {
		case firstlook.RuleDuplicateIndex, firstlook.RuleRedundantIndex:
			kind, phrase := "drop", "identical to public."
			if x.Rule == firstlook.RuleRedundantIndex {
				kind, phrase = "review", "lead public."
			}
			_, tail, ok := strings.Cut(x.Detail, phrase)
			if !ok {
				t.Fatal(x.Detail)
			}
			keep, _, _ := strings.Cut(tail, " ")
			keep = strings.TrimSuffix(keep, ",")
			rows = append(rows, kind+" "+object+" "+keep+" "+plainFixture(x.SuggestedSQL))
		case firstlook.RuleUnindexedFK:
			table, _, _ := strings.Cut(object, ".")
			if table == "parted" {
				if strings.Contains(x.SuggestedSQL, "CONCURRENTLY") {
					t.Fatal(x.SuggestedSQL)
				}
				rows = append(rows, "fk parted")
			} else {
				rows = append(rows, "fk "+table+" "+plainFixture(x.SuggestedSQL))
			}
		case firstlook.RuleSequenceRunway:
			rows = append(rows, "counter "+object)
		}
	}
	return rows
}

func recurringCatalog(t *testing.T, db *pgxpool.Pool, w detectfixture.Expected) ([]string, []string) {
	got := analyzer.RecurringDetectorFixture(t, db)
	var rows, actions []string
	for _, f := range got.Duplicates {
		kind := "drop"
		if _, subset := f.Detail["subset_index"]; subset {
			kind = "review"
			if f.ActionRisk != "high_risk" {
				t.Fatalf("unattended subset: %+v", f)
			}
		}
		name := strings.TrimPrefix(f.ObjectIdentifier, "public.")
		keep := strings.TrimPrefix(f.Detail["keep_index"].(string), "public.")
		rows = append(rows, kind+" "+name+" "+keep+" "+plainFixture(f.RecommendedSQL))
		actions = append(actions, f.RecommendedSQL)
	}
	for _, f := range got.MissingFK {
		table := strings.TrimPrefix(f.Detail["table"].(string), "public.")
		if table == "parted" {
			if f.RecommendedSQL != "" || f.Detail["partition_plan"] == nil {
				t.Fatalf("parent: %+v", f)
			}
			rows = append(rows, "fk parted")
			continue
		}
		rows = append(rows, "fk "+table+" "+plainFixture(f.RecommendedSQL))
		actions = append(actions, f.RecommendedSQL)
	}
	for _, f := range got.Sequences {
		rows = append(rows, "counter "+strings.TrimPrefix(f.ObjectIdentifier, "public."))
		if f.RecommendedSQL != "" {
			t.Fatal("automatic sequence change")
		}
	}
	tableActions(t, got.Safety, "cleanup_switched_off", w.Cleanup)
	tableActions(t, got.Statistics, "stale_statistics", w.Statistics)
	return rows, actions
}

func tableActions(t *testing.T, findings []analyzer.Finding, category string, want []string) {
	t.Helper()
	var got []string
	for _, f := range findings {
		if f.Category != category || f.ObjectType != "table" {
			continue
		}
		got = append(got, strings.TrimPrefix(f.ObjectIdentifier, "public."))
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s got %v want %v", category, got, want)
	}
}
