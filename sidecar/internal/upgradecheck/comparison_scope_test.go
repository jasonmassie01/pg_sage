package upgradecheck

import (
	"slices"
	"strings"
	"testing"
)

// Immutable inputs. Parallel cases need no shared server state. The paired server
// test checks these observations against actual extension catalogs and their API.
func TestPG19ComparisonNeverConfirmsDeployment(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 2} {
		for _, linked := range []bool{true, false} {
			r := limitReport(Check{})
			f := limitFacts(n)
			f.comparison = memberScope(input{target: r.Target,
				opts: Options{TargetProvider: "azure"}})
			f.available["trial_0002"] = []string{"1.0", "2.0"}
			f.offers = map[string]extensionOffer{
				"trial_0001": {preferred: "1.0"},
				"trial_0002": {preferred: "2.0", pair: true, linked: linked},
			}
			if linked {
				f.offers["trial_0002"] = extensionOffer{
					preferred: "2.0", pair: true, linked: true, path: "1.0--2.0",
				}
			}
			c := f.assessExtensions(r.SourceMajor, r.Target)
			b := newBrief(limitReport(c), f, BriefOptions{})
			if c.Status == Pass || !c.Incomplete || !strings.Contains(c.Reason, f.comparison) ||
				!slices.Contains(b.Blockers.Unknown, "U2") || b.Blockers.State != SectionUnknown ||
				b.Blockers.Summary == NoBlockersFound || len(b.ExtensionPath.Items) != n {
				t.Errorf("installed=%d linked=%t lost comparison scope: %+v %+v",
					n, linked, c, b.Blockers)
			}
			if n == 2 && (len(c.Rows) != 1 || c.Rows[0]["extension"] != "trial_0002" ||
				c.Total != 1 || c.Status != Warn) {
				t.Errorf("update evidence was lost: %+v", c)
			}
		}
	}
}

func TestPG19ReceiverScope(t *testing.T) {
	t.Parallel()
	for _, method := range []string{Logical, BlueGreen} {
		for _, comparison := range []bool{false, true} {
			r := limitReport(Check{})
			r.Target.Method = method
			f := limitFacts(2)
			f.available["trial_0001"] = []string{}
			f.offers = map[string]extensionOffer{
				"trial_0001": {preferred: "2.0"},
				"trial_0002": {preferred: "1.0", required: true},
			}
			if comparison {
				f.comparison = memberScope(input{target: r.Target})
			}
			c := f.assessExtensions(r.SourceMajor, r.Target)
			r = limitReport(c)
			r.Target.Method = method
			b := newBrief(r, f, BriefOptions{})
			if c.Total != 2 || len(c.Rows) != 2 || len(b.ExtensionPath.Items) != 2 ||
				!strings.Contains(b.ExtensionPath.Items[0].Path, "no fresh installation") ||
				!strings.Contains(b.ExtensionPath.Items[1].Path, "source column needs") {
				t.Fatalf("lost observed receiver requirements on %s: %+v", method, c)
			}
			if !comparison {
				u2, _ := r.Check("U2")
				group := Blocker{Check: "U2", Title: u2.Title, Reason: c.Reason, Total: 2}
				if c.Status != Block || c.Incomplete || len(b.Blockers.Items) != 1 ||
					b.Blockers.Items[0] != group || !b.ExtensionPath.Items[0].Blocker ||
					!strings.Contains(b.Checklist[0].Detail, "1 blocked, 1 more to review") {
					t.Errorf("lost the actual installation blocker on %s: %+v", method, b.Blockers)
				}
			} else if c.Status != Warn || !c.Incomplete || len(b.Blockers.Items) != 0 ||
				b.ExtensionPath.Items[0].Blocker || !slices.Contains(b.Blockers.Unknown, "U2") ||
				!strings.Contains(c.Reason, f.comparison) || b.Blockers.State != SectionUnknown {
				t.Errorf("%s confused the comparison with the deployment: %+v", method, c)
			}
		}
	}
}
