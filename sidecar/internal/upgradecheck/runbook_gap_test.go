package upgradecheck

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Public advice over an already finished survey. The tests change only result
// values and use no database, driver, owner decisions or external state.
func TestRunbookUncheckedMember(t *testing.T) {
	t.Parallel()
	for _, enc := range []bool{false, true} {
		t.Run(fmt.Sprintf("encoding=%t", enc), func(t *testing.T) {
			t.Parallel()
			r := planSample(t, nil)
			if enc {
				r.Shared[0] = encodingBlocker()
			}
			d := &r.Local.Databases[2]
			d.Name = "west\n\"old\""
			d.Checks = nil
			d.Gap = "Could not inspect this database."
			r.Local.Complete = false
			r.Local.Status = Unknown
			r.Text[2].Name = d.Name
			r.Text[2].Check = missingText()
			r.evaluate()

			want := Unknown
			if enc {
				want = Block
			}
			if r.Status != want || r.Complete || !strings.Contains(r.Summary, "incomplete") ||
				!strings.Contains(r.Summary, fmt.Sprintf("Database %q was not checked", d.Name)) ||
				!strings.Contains(r.Summary, "16398") || strings.ContainsAny(r.Summary, "\r\n") ||
				!strings.HasPrefix(r.Steps[0], "Hold") {
				t.Fatalf("missing database, wrong verdict or unsafe display: %+v", r)
			}
			if enc {
				requireEncodingBlocker(t, r)
				if !strings.Contains(r.Summary, "block") {
					t.Errorf("block hidden: %s", r.Summary)
				}
			}
			b, err := json.Marshal(r)
			var got Runbook
			if err != nil || json.Unmarshal(b, &got) != nil || got.Summary != r.Summary ||
				got.Local.Databases[2].Name != d.Name || got.Status != want || got.Complete {
				t.Fatalf("lost the gap in JSON: %v", err)
			}
		})
	}
}

func TestRunbookDistinguishesPartialWork(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	r.Shared[0] = encodingBlocker()
	r.evaluate()
	if !r.Complete || r.Status != Block || strings.Contains(r.Summary, "not checked") {
		t.Fatalf("a known encoding blocker is not a failed survey: %s", r.Summary)
	}
	r.Local.Complete = false
	r.Local.Status = Unknown
	d := &r.Local.Databases[2]
	d.Gap = "Missing checks (casts, network_keys)."
	d.Checks = d.Checks[:2]
	r.evaluate()
	if r.Complete || r.Status != Block || d.CompletedChecks() != 2 ||
		!strings.Contains(r.Summary, "incomplete") || strings.Contains(r.Summary, "not checked") {
		t.Fatalf("partial checks dropped: %+v", r)
	}
	r.Local.Databases = nil
	r.evaluate()
	if strings.Contains(r.Summary, "not checked") || strings.Contains(r.Summary, "west") {
		t.Errorf("invented a database from a shared OID: %s", r.Summary)
	}
}

func TestRunbookSeveralGaps(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	for i := 1; i < len(r.Local.Databases); i++ {
		d := &r.Local.Databases[i]
		d.Gap = "Retry this survey."
		d.Checks = []Check{}
		r.Text[i].Check = missingText()
	}
	r.Local.Status = Unknown
	r.Local.Complete = false
	r.evaluate()
	s := r.Summary
	r.evaluate()
	if !strings.Contains(s, "\"postgres\" was not checked") ||
		!strings.Contains(s, "1 more database") ||
		strings.Contains(s, "1 more databases") || r.Summary != s || r.Local.Databases[2].Gap == "" ||
		r.Status != Unknown || r.Complete {
		t.Fatalf("missing scope or unstable: %q then %q", s, r.Summary)
	}
}

func TestRunbookEncodingEvidence(t *testing.T) {
	modes := []string{"known", "missing", "zero", "different", "kind", "wrong check", "partial"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := planSample(t, nil)
			r.Shared[0] = encodingBlocker()
			c := &r.Shared[0]
			switch mode {
			case "missing":
				r.Local.Databases = nil
			case "zero":
				r.Local.Databases[2].OID = 0
				c.Rows[0]["object"] = "0"
			case "different":
				c.Rows[0]["object"] = "123"
			case "kind":
				c.Rows[0]["kind"] = "database"
			case "wrong check":
				c.ID = "other"
			case "partial":
				c.Incomplete = true
			}
			r.evaluate()
			known := mode == "known" || mode == "partial"
			if r.Status != Block || strings.Contains(r.Summary, "MULE_INTERNAL") != known ||
				strings.Contains(r.Summary, "\"west\"") != known ||
				strings.Contains(r.Summary, "not checked") {
				t.Errorf("shared blocker identity lost or invented: %q", r.Summary)
			}
		})
	}
}

func TestRunbookMixedGaps(t *testing.T) {
	t.Parallel()
	r := planSample(t, nil)
	r.Local.Status = Unknown
	r.Local.Complete = false
	r.Local.Databases = []CopyDatabase{
		{Name: "partial", OID: 99999, Checks: r.Local.Databases[0].Checks[:2], Gap: "Interrupted."},
		{Name: "empty", OID: 90001},
		{Name: "first", OID: 2, Gap: "Not inspected."},
		{Name: "next", OID: 3, Gap: "Not inspected."},
		{Name: "last", OID: 4, Gap: "Not inspected."},
	}
	r.evaluate()
	if !strings.Contains(r.Summary, "\"first\" was not checked") ||
		!strings.Contains(r.Summary, "2 more databases") || r.Status != Unknown || r.Complete {
		t.Errorf("mixed counts: %q", r.Summary)
	}
	r.Local.Databases = []CopyDatabase{{Gap: "Unknown database."}}
	r.evaluate()
	if strings.Contains(r.Summary, "\"\"") || strings.Contains(r.Summary, "OID 0") ||
		!strings.Contains(r.Summary, "incomplete") {
		t.Errorf("fabricated member: %s", r.Summary)
	}
}

func TestRunbookEncodingAmbiguousMember(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"conflict", "unconfirmed"} {
		r := planSample(t, nil)
		r.Shared[0] = encodingBlocker()
		if mode == "conflict" {
			r.Local.Databases[0].OID = r.Local.Databases[2].OID
		} else {
			r.Local.Problem = "Inventory changed."
		}
		r.Local.Complete = false
		r.evaluate()
		if r.Status != Block || r.Complete || !strings.Contains(r.Summary, "incomplete") ||
			strings.Contains(r.Summary, "MULE_INTERNAL") ||
			!strings.Contains(r.Shared[0].Reason, "MULE_INTERNAL") {
			t.Errorf("%s: blocker lost or wrong name stated: %q", mode, r.Summary)
		}
	}
}
