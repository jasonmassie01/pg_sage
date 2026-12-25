package modelpass

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// A shared "from zero" can silently attach the baseline of one counter to
// another. Accept a single observation of a rise only when one hourly receipt
// contains both adjacent samples. Never pool projections to make a pair.
var (
	zeroStart = regexp.MustCompile(`(?i)\b(?:rose|risen|rise|rising|grew|grown|growth|jumped|` +
		`increas(?:e|ed|ing)|went up|climbed|changed|moved|shifted|up|fell|decreased) ` +
		`from (?:a |the )?(?:baseline of )?zero\b`)
	zeroRise = regexp.MustCompile(`(?i)^(calls|rows returned|temporary writes|buffer reads) ` +
		`(?:rose|increased|grew) from zero\.?$`)
	hourlyID = regexp.MustCompile(`^review/[0-9]+/[0-9]+/history_[0-9]+$`)
)

func checkZeroStart(text string, cited []agentloop.Evidence) error {
	text = strings.Join(strings.Fields(text), " ")
	if !zeroStart.MatchString(text) {
		return nil
	}
	m := zeroRise.FindStringSubmatch(text)
	if m == nil {
		return errUnsupportedObservation
	}
	key := map[string]string{"calls": "calls", "rows returned": "rows_returned",
		"temporary writes": "temp_writes", "buffer reads": "reads"}[strings.ToLower(m[1])]
	matched := false
	for _, e := range cited {
		if !hourlyID.MatchString(e.ID) {
			continue
		}
		if !observedRise(e.Text, key) {
			return errUnsupportedObservation
		}
		matched = true
	}
	if !matched {
		return errUnsupportedObservation
	}
	return nil
}

func observedRise(raw, key string) bool {
	var h struct {
		Profile, View, Scope, Source string
		Excluded                     *int                         `json:"excluded_rows"`
		Resets                       *int                         `json:"reset_rows"`
		Rows                         []map[string]json.RawMessage `json:"rows"`
	}
	if json.Unmarshal([]byte(raw), &h) != nil || h.Profile != "review_telemetry_v1" ||
		h.View != "review_hourly" || h.Source != "sage.query_rollup_hourly" ||
		h.Scope != "current database" || h.Excluded == nil || *h.Excluded != 0 ||
		h.Resets == nil || *h.Resets != 0 {
		return false
	}
	var prior, recent *uint64
	for _, row := range h.Rows {
		switch string(row["hours_ago"]) {
		case "2":
			if prior != nil || json.Unmarshal(row[key], &prior) != nil || prior == nil {
				return false
			}
		case "1":
			if recent != nil || json.Unmarshal(row[key], &recent) != nil || recent == nil {
				return false
			}
		}
	}
	return prior != nil && *prior == 0 && recent != nil && *recent > 0
}
