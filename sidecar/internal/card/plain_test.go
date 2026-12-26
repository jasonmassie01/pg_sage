package card_test

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/findingcat"
)

// Seven of eleven issues on a new install had the same title, "An issue needs
// a closer look", among them a table open to outsiders. Every issue names its
// subject. Pure functions of their arguments: no concurrent access tests.

const saysNothing = "An issue needs a closer look"

func factOf(category, title, object string, detail map[string]any) card.Card {
	return card.FromFact(card.Fact{ID: "finding:shop:" + category + ":" + object,
		DatabaseName: "shop", Title: title, Category: category, Object: object,
		Severity: "warning", Detail: detail})
}

func TestIssuesOfANewInstallSayWhatTheyAre(t *testing.T) {
	for _, tc := range []struct{ category, title, object, want string }{
		{"agent_posture:AP-03",
			"Table public.customers is reachable by exposed roles without row-level security",
			"public.customers", "rows of customers"},
		{"agent_posture:AP-11", "Local WAL archiving is not configured", "archive_mode",
			"Recovery"},
		{"agent_posture:AP-15", "Relations granted to PUBLIC", "public", "Every login"},
		{"duplicate_index", "Duplicate index public.idx_orders_status_b " +
			"(same as public.idx_orders_status_a)", "public.idx_orders_status_b", "spare copy"},
		{"schema_lint:lint_serial_usage",
			"Column public.order_items.id uses legacy serial type instead of identity",
			"public.order_items/column=id", "order_items.id uses"},
		{"wal_archive_failing", "WAL archiving is failing", "archiver", "not backed up"},
	} {
		got := factOf(tc.category, tc.title, tc.object, nil)
		if !strings.Contains(got.Title, tc.want) || got.Title == saysNothing {
			t.Errorf("%s: title %q, want it to say %q", tc.category, got.Title, tc.want)
		}
		if strings.Contains(got.Effect, "evidence") || strings.Contains(got.Effect, "Check what") {
			t.Errorf("%s: effect %q says nothing", tc.category, got.Effect)
		}
		if err := card.Validate(got); err != nil {
			t.Errorf("%s: %v", tc.category, err)
		}
	}
}

func TestAnIndexThatOnlyOverlapsIsNoSpareCopy(t *testing.T) {
	got := factOf("duplicate_index", "Subset index", "public.idx_a",
		map[string]any{"subset_index": "public.idx_a"})
	if strings.Contains(got.Title, "copy") || !strings.Contains(got.Title, "longer index") {
		t.Fatalf("title %q claims two equal indexes", got.Title)
	}
}

// A jargon title of any registered category, or of none, still leaves a card
// that names the object and passes the rules.
func TestEveryCategoryNamesItsObject(t *testing.T) {
	names := []string{"not_registered"}
	for _, c := range findingcat.All() {
		name := c.Name
		if c.Prefix {
			name += "something_new"
		}
		names = append(names, name)
	}
	for _, name := range names {
		a := factOf(name, "WAL bloat verdict", "public.orders", nil)
		if a.Title == saysNothing || a.Title == "" {
			t.Errorf("%s: title %q", name, a.Title)
		}
		if err := card.Validate(a); err != nil {
			t.Errorf("%s: %v in %+v", name, err, a)
		}
	}
	if len(names) < 100 {
		t.Fatalf("only %d categories were checked", len(names))
	}
	a := factOf("not_registered", "WAL bloat verdict", "public.orders", nil)
	b := factOf("not_registered", "WAL bloat verdict", "public.tickets", nil)
	if a.Title == b.Title || !strings.Contains(a.Title, "orders") {
		t.Fatalf("two objects, titles %q and %q", a.Title, b.Title)
	}
}

func TestPlainTextIsSafeWithoutAnObject(t *testing.T) {
	for _, object := range []string{"", "  ",
		strings.Repeat("x", 63) + "." + strings.Repeat("y", 63),
		"a\nb", "public.order_items/column=customer_reference_number"} {
		got := factOf("schema_lint:lint_no_primary_key", "no wal", object, nil)
		if err := card.Validate(got); err != nil || strings.Contains(got.Title, "\n") ||
			object != "" && got.Title == saysNothing {
			t.Errorf("object %q: %q %v", object, got.Title, err)
		}
	}
}
