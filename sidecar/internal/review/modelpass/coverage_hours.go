package modelpass

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

const (
	coverageID = "coverage/window/all"
	// Only descriptors of measurement or coverage may qualify the two fields.
	// Another noun such as CPU, wait or review_hourly starts a different subject.
	fieldWords = `(?:(?:statement|execution|coverage|covered|observed|measured|recorded|` +
		`reported|estimated|sampled|captured|total|number of|the) )*`
	hoursField = fieldWords + `hours`
	shareField = fieldWords + `share`
	joinFields = `,? (?:and|as well as) `
)

var (
	hourBreak = regexp.MustCompile(`[.;!]`)
	// Keep coordinated fields together in either order. Bind "coverage"
	// inside this subject, not to a different clause or reader in the sentence.
	hourAssertion = regexp.MustCompile(`\b(?:coverage summary (?:shows|reports) )?(?:` +
		hoursField + `(?:` + joinFields + shareField + `)?|` +
		shareField + joinFields + hoursField + `),? ` +
		`(?:are|were|remain|remained) (?:both )?(null|zero)\b`)
	hourModifier = regexp.MustCompile(`\b(null|zero|no) ` + hoursField + `\b`)
)

// The work pack's Coverage.Hours is a count. It cannot report null. The
// coverage share, deallocation growth and live reader have different semantics.
func checkCoverageHours(text string, cited []agentloop.Evidence) error {
	if !strings.Contains(strings.ToLower(text), "hours") {
		return nil
	}
	for _, sentence := range hourBreak.Split(strings.ToLower(text), -1) {
		s := strings.Join(strings.Fields(sentence), " ")
		if qualifiedStatus.MatchString(s) {
			continue
		}
		for _, re := range []*regexp.Regexp{hourAssertion, hourModifier} {
			for _, m := range re.FindAllStringSubmatch(s, -1) {
				if !strings.Contains(m[0], "coverage ") && !strings.Contains(m[0], "covered ") {
					continue
				}
				if m[1] == "null" || !citedZeroHours(cited, strings.Contains(m[0], "share")) {
					return errUnsupportedObservation
				}
			}
		}
	}
	return nil
}

// Validate every cited coverage fact. Missing fields, another view's
// observed_hours and the pack's hours_missing counter cannot establish zero.
func citedZeroHours(cited []agentloop.Evidence, shared bool) bool {
	found := false
	for _, e := range cited {
		if e.ID != coverageID {
			continue
		}
		body, ok := strings.CutPrefix(e.Text, coverageID+" ")
		var v struct {
			ID    string          `json:"id"`
			Hours json.RawMessage `json:"hours"`
			Share json.RawMessage `json:"covered_exec_share"`
		}
		if !ok || json.Unmarshal([]byte(body), &v) != nil || v.ID != coverageID ||
			string(v.Hours) != "0" || shared && string(v.Share) != "0" {
			return false
		}
		found = true
	}
	return found
}
