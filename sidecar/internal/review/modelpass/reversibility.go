package modelpass

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// Match direct assertions about the candidate. A question, a conditional
// warning or a discussion of other actions does not assert this flag.
const actionName = `(?:(?:table-level|per-table) )?(?:autovacuum )?(?:configuration |index )?` +
	`(?:candidate|action|proposal|change|adjustment|removal|drop|tuning)\b`

var (
	statusBreak     = regexp.MustCompile(`[.;!]|\s+(?:but|and)\s+`)
	qualifiedStatus = regexp.MustCompile(`\?|\b(?:if|unless|whether|provided|only when)\b|` +
		`^(?:verify|confirm|consider|check|avoid|review|ensure|assess|do not|never)\b`)
	statusPredicate = regexp.MustCompile(`^(?:it|(?:the |this )?(?:proposed |candidate )?` +
		actionName + `|dropping (?:the |this )?(?:unused )?(?:secondary )?index) ` +
		`(is|is not|isn't|isn’t)(?: an?)? (irreversible|reversible)\b`)
	statusModifier = regexp.MustCompile(`^(?:(?:the |this )?candidate proposes )?` +
		`(?:a |an |the |this )?(irreversible|reversible) ` + actionName)
	// The removal assertion can occur after a statement about workload coverage.
	removalStatus = regexp.MustCompile(`\bbefore (?:the |an? )?(irreversible|reversible) ` +
		`(?:index )?removal in production\b`)
)

func assertedReversibility(s string) (value, asserted bool) {
	if qualifiedStatus.MatchString(s) {
		return false, false
	}
	if m := statusPredicate.FindStringSubmatch(s); m != nil {
		if m[1] != "is" {
			return m[2] == "irreversible", true
		}
		return m[2] == "reversible", true
	}
	if m := statusModifier.FindStringSubmatch(s); m != nil {
		return m[1] == "reversible", true
	}
	if m := removalStatus.FindStringSubmatch(s); m != nil {
		return m[1] == "reversible", true
	}
	return false, false
}

func (c *checker) checkReversibility(text string, cited []agentloop.Evidence) error {
	if c.candidateID == "" {
		return nil
	}
	text = strings.ToLower(text)
	if !strings.Contains(text, "reversible") {
		return nil
	}
	var observed *bool
	for _, sentence := range statusBreak.Split(text, -1) {
		value, asserted := assertedReversibility(strings.Join(strings.Fields(sentence), " "))
		if !asserted {
			continue
		}
		if observed == nil {
			observed = c.citedReversibility(cited)
		}
		if observed == nil || *observed != value {
			return errUnsupportedObservation
		}
	}
	return nil
}

// Missing or null status must never default to an irreversible action.
func (c *checker) citedReversibility(cited []agentloop.Evidence) *bool {
	var status *bool
	for _, e := range cited {
		if e.ID != candidatePrefix+c.candidateID {
			continue
		}
		var v struct {
			ID         string `json:"candidate_id"`
			Reversible *bool  `json:"reversible"`
		}
		if json.Unmarshal([]byte(e.Text), &v) != nil || v.ID != c.token(c.candidateID) ||
			v.Reversible == nil || (status != nil && *status != *v.Reversible) {
			return nil
		}
		status = v.Reversible
	}
	return status
}
