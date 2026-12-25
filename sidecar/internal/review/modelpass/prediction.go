package modelpass

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/review/candidate"
)

// A write forecast can omit the measured HOT fraction while still explicitly
// describing the HOT exception. Only reject direct contradictions of the latter.
var (
	hotOmission = regexp.MustCompile(`\b(?:ignores|ignoring|overlooks|overlooking|omits|omitting|` +
		`does(?: not|n't) account for|fails to account for) (?:the )?` +
		`(?:hot|heap[- ]only(?: tuple)?) updates?\b`)
	certainSavings = regexp.MustCompile(`\b(?:(?:treats|presents|assumes|models) (?:the )?` +
		`(?:(?:upper[- ]bound|predicted|estimated) )?(?:index )?write(?:[- ]block)? savings ` +
		`(?:as|are)|(?:predicted |estimated )?(?:index )?write(?:[- ]block)? savings are) ` +
		`(?:certain|guaranteed)\b`)
)

func (c *checker) checkPrediction(text string) error {
	if c.candidateID == "" {
		return nil
	}
	text = strings.Join(strings.Fields(strings.ToLower(text)), " ")
	for _, clause := range statusBreak.Split(text, -1) {
		clause = strings.TrimSpace(clause)
		if qualifiedStatus.MatchString(clause) {
			continue
		}
		hot, certain := hotOmission.MatchString(clause), certainSavings.MatchString(clause)
		if !hot && !certain {
			continue
		}
		if p, ok := c.indexWriteForecast(); ok {
			if hot && strings.Contains(p.Source, "a HOT update writes none") ||
				certain && strings.Contains(p.Source, "an upper bound") {
				return errUnsupportedObservation
			}
		}
	}
	return nil
}

// Resolve the candidate being ranked, even when a claim instead cites an
// unrelated fact. That fact cannot change the description of the forecast.
func (c *checker) indexWriteForecast() (candidate.Prediction, bool) {
	for _, e := range c.evidence {
		if e.ID != candidatePrefix+c.candidateID || e.Digest != c.candidateID {
			continue
		}
		var v candidateView
		if json.Unmarshal([]byte(e.Text), &v) == nil && v.ID == c.token(c.candidateID) &&
			v.Generator == "indexes" && v.Prediction.Metric == "index_write_blocks_per_day" {
			return v.Prediction, true
		}
	}
	return candidate.Prediction{}, false
}
