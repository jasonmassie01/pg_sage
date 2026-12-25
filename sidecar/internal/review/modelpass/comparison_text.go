package modelpass

import (
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// Bind direct statements about mean query duration. Other measures such as
// total time, row counts per call or buffer reads have different denominators.
const (
	durationTerm = `(?:time|duration|latency|runtime)`
	callUnit     = `per[- ](?:call|execution)`
	timeTerm     = `(?:(?:query|statement|execution|response|elapsed) ){0,2}` + durationTerm
	callMetric   = `(?:(?:(?:mean|average) )?(?:` + timeTerm + ` ` + callUnit + `|` +
		callUnit + ` ` + timeTerm + `)|(?:mean|average) ` + timeTerm + `)`
)

var (
	// An adjoining clause may concern a different subject or mention
	// missing workload coverage without redefining a query measurement.
	callPunctuation = strings.NewReplacer("‑", "-", "‐", "-", "?", "?.",
		" though ", ";", " while ", ";", " whereas ", ";", " although ", ";",
		" even as ", ";", " despite ", ";")
	callTrend = regexp.MustCompile(`\b(?:` + callMetric + ` ` +
		`(?:(?:has|had|is|was|became|remained|now|also|sharply|significantly) )*` +
		`(increased|rose|risen|grew|grown|climbed|jumped|higher|longer|(?:went )?up|` +
		`doubled|more than doubled|decreased|fell|fallen|declined|dropped|lower|shorter|` +
		`(?:went )?down|unchanged|flat|the same|worsened|improved|increase|rise|growth|` +
		`jump|spike|regression|decline|decrease|drop|reduction|improvement)|` +
		`(rising|increased|higher|elevated|longer|lower|shorter|decreased|falling|` +
		`stable|unchanged) (?:the )?` + callMetric + `|` +
		`(increase|rise|growth|decline|decrease|drop) in (?:the )?` + callMetric + `|` +
		`(?:query|statement) (?:has |had |is |was |became )?(regressed|slower|faster)|` +
		`query (regression) (?:is |was )?(?:confirmed|verified|observed|detected)|` +
		`(?:confirmed|verified|detected|observed) (?:a )?query (regression))\b`)
	wholeWorkload = regexp.MustCompile(`\b(?:database[- ]wide|workload[- ]wide|` +
		`overall workload|aggregate workload|across (?:(?:the|all) )?(?:workload|database|queries))\b`)
	specificQuery = regexp.MustCompile(`\b(?:(?:the|this|that|selected|individual|same) ` +
		`(?:query|statement)|(?:query|statement)(?:['’]s| (?:regressed|slower|faster))|` +
		`query regression)\b`)
	uncertainTrend = regexp.MustCompile(`\b(?:(?:no|insufficient|little) (?:evidence|proof)|` +
		`(?:cannot|can't|does not|do not) (?:show|confirm|conclude|prove|infer|establish|tell)|` +
		`(?:prevents|precludes) (?:confirming|inferring|establishing)|` +
		`unverified|unconfirmed|uncertain|potential|possible|hypothetical|suspected)` +
		`(?: that| of)?(?: an?| the| any)?(?: recent)? $`)
	tentativeResult = regexp.MustCompile(`^ (?:(?:remains|is|was) ` +
		`(?:unverified|unconfirmed|uncertain|hypothetical|possible)|` +
		`(?:cannot|can't|could not) be (?:confirmed|verified|established|inferred))\b`)
	forecastResult = regexp.MustCompile(`\b(?:predicts?|predicted|projected|forecast|expects?|` +
		`expected|yield|(?:may|could|can|might|would|should)(?: have| lead to| cause| result in|` +
		` produce| yield)?)(?: an?| the)? $`)
	// An explicit comparison against the whole survey does not claim that
	// two adjacent hours were available. It cannot establish a regression.
	relativeMean    = regexp.MustCompile(`^(?:higher|lower|longer|shorter) `)
	broaderBaseline = regexp.MustCompile(`^ (?:than|relative to|compared (?:to|with)) ` +
		`(?:the )?(?:overall|broader|whole[- ]window) (?:workload |survey )?` +
		`(?:aggregate|mean|average)\b`)
)

func (c *checker) checkCallTrends(text string, cited []agentloop.Evidence) error {
	for _, s := range statusBreak.Split(callPunctuation.Replace(norm(text)), -1) {
		s = strings.TrimSpace(s)
		if strings.HasSuffix(s, "?") {
			continue
		}
		for _, m := range callTrend.FindAllStringSubmatchIndex(s, -1) {
			before, after := s[:m[0]], s[m[1]:]
			if qualifiedStatus.MatchString(before) || uncertainTrend.MatchString(before) ||
				tentativeResult.MatchString(after) || forecastResult.MatchString(before) ||
				(relativeMean.MatchString(s[m[0]:m[1]]) && broaderBaseline.MatchString(after)) {
				continue
			}
			// A comparison of the selected query cannot borrow an overall
			// workload citation simply by mentioning it as a qualifier.
			workload := wholeWorkload.MatchString(s) && !specificQuery.MatchString(s)
			means, ok := c.citedMeans(cited, workload)
			if !ok {
				return errUnsupportedObservation
			}
			for i := 2; i < len(m); i += 2 {
				if m[i] >= 0 && !means.supports(s[m[i]:m[i+1]]) {
					return errUnsupportedObservation
				}
			}
		}
	}
	return nil
}

func (m callMeans) supports(trend string) bool {
	switch trend {
	case "increase", "increased", "rise", "rose", "risen", "grew", "grown", "growth", "climbed",
		"jump", "jumped", "spike", "higher", "longer", "up", "went up", "slower",
		"worsened", "rising", "elevated":
		return m.recent > m.prior
	case "decrease", "decreased", "fell", "fallen", "decline", "declined", "drop", "dropped",
		"lower", "shorter", "down", "went down", "faster", "reduction", "improvement",
		"improved", "falling":
		return m.recent < m.prior
	case "unchanged", "flat", "the same", "stable":
		return m.recent == m.prior
	case "doubled", "regression", "regressed":
		return m.recent >= 2*m.prior
	case "more than doubled":
		return m.recent > 2*m.prior
	}
	return false
}
