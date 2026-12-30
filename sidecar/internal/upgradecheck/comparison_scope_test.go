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
