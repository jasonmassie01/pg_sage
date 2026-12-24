package modelpass

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

var (
	receiptID    = regexp.MustCompile(`^review/([1-9][0-9]*)/[1-9][0-9]*/(probe|history)_[1-9][0-9]*$`)
	indexSummary = regexp.MustCompile(`^all ([1-9][0-9]*) (?:cataloged )?indexes report ` +
		`(?:0 cumulative local scans, but stats_reset is null and replica_usage is unknown|` +
		`zero local scans \(cumulative_scans=0, zero_local_scans=([1-9][0-9]*)\) ` +
		`with stats_reset=null and replica_usage=unknown)$`)
	emptyCoverage = regexp.MustCompile(`^review_coverage has 0 observed hours across the ` +
		`([1-9][0-9]?)-hour window(?:, leaving database-wide execution coverage and ` +
		`epoch breaks unverified)?$`)
)

func (c *checker) receiptKind(e agentloop.Evidence) string {
	m := receiptID.FindStringSubmatch(e.ID)
	if m == nil || c.runID != 0 && m[1] != strconv.FormatInt(c.runID, 10) ||
		e.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(e.Text))) {
		return ""
	}
	return m[2]
}

// A whole database observation must come from a single unmodified reader
// response. Do not pool observations across calls, reviews or candidates.
func (c *checker) observedSnapshot(text string, cited []agentloop.Evidence) bool {
	if c.scope != nil || c.candidateID != "" || len(cited) != 1 {
		return false
	}
	e := cited[0]
	kind := c.receiptKind(e)
	if kind == "" {
		return false
	}
	text = strings.TrimSuffix(strings.TrimSpace(text), ".")
	if kind == "history" {
		return missingCoverage(text, e.Text)
	}
	var r struct {
		Profile, Scope, Topic string
		Observed              time.Time                  `json:"observed_at"`
		Values                map[string]json.RawMessage `json:"values"`
	}
	if json.Unmarshal([]byte(e.Text), &r) != nil || r.Profile != "review_catalog_v1" ||
		r.Scope != "current database" || r.Observed.IsZero() {
		return false
	}
	switch r.Topic {
	case "index_usage":
		return noLocalScans(strings.ToLower(text), r.Values)
	case "vacuum":
		return vacuumCounts(strings.ToLower(text), r.Values)
	case "locks":
		return lockCounts(text, r.Observed, r.Values)
	}
	return false
}

func noLocalScans(text string, v map[string]json.RawMessage) bool {
	m := indexSummary.FindStringSubmatch(text)
	return m != nil && (m[2] == "" || m[1] == m[2]) &&
		string(v["indexes"]) == m[1] && string(v["zero_local_scans"]) == m[1] &&
		string(v["cumulative_scans"]) == "0" && string(v["stats_reset"]) == "null" &&
		string(v["replica_usage"]) == `"unknown"`
}

func vacuumCounts(text string, v map[string]json.RawMessage) bool {
	body, ok := strings.CutPrefix(text, "catalog vacuum telemetry shows ")
	if !ok {
		body, ok = strings.CutPrefix(text, "the vacuum signal reports ")
		if !ok {
			return false
		}
	}
	body = strings.TrimSuffix(body, " at observation time")
	// pg_stat_progress_vacuum includes manual vacuum. Only an empty sample
	// establishes the count for autovacuum alone.
	body = strings.Replace(body, ", 0 active autovacuum workers,", ", 0 active_workers,", 1)
	return countList(body, v, "tables", "active_workers", "vacuumed_tables", "estimated_dead_rows")
}

func lockCounts(text string, observed time.Time, v map[string]json.RawMessage) bool {
	body, stamp, timed := strings.Cut(text, " at ")
	if timed && stamp != observed.UTC().Format(time.RFC3339Nano) {
		return false
	}
	body, start := strings.CutPrefix(strings.ToLower(body), "the locks signal reports ")
	body, end := strings.CutSuffix(body, ", and oldest_xact_seconds=null")
	return start && end && string(v["oldest_xact_seconds"]) == "null" &&
		countList(body, v, "sessions", "waiting_for_lock")
}

// Compare each label once to its exact JSON integer, with no coercion of
// missing, null, decimal or quoted values. The metric order can vary.
func countList(body string, v map[string]json.RawMessage, keys ...string) bool {
	remaining := make(map[string]bool, len(keys))
	for _, key := range keys {
		remaining[key] = true
	}
	for _, pair := range strings.Split(body, ", ") {
		n, key, ok := strings.Cut(strings.TrimPrefix(pair, "and "), " ")
		if !ok || !remaining[key] || n != string(v[key]) {
			return false
		}
		if _, err := strconv.ParseUint(n, 10, 64); err != nil {
			return false
		}
		delete(remaining, key)
	}
	return len(remaining) == 0
}

// An empty filtered result is insufficient. Verify the view's own coverage
// before filtering, including the complete list of missing UTC hours.
func missingCoverage(text, raw string) bool {
	m := emptyCoverage.FindStringSubmatch(strings.ToLower(text))
	if m == nil {
		return false
	}
	var r struct {
		Profile, Scope, Source, View string
		Start, End                   time.Time
		Observed                     *int  `json:"observed_hours"`
		Hours                        int   `json:"requested_hours"`
		Missing                      []int `json:"missing_hours_ago"`
		Rows                         []json.RawMessage
	}
	if json.Unmarshal([]byte(raw), &r) != nil || r.Profile != "review_telemetry_v1" ||
		r.Scope != "current database" || r.Source != "sage.query_rollup_coverage" ||
		r.View != "review_coverage" || r.Observed == nil || *r.Observed != 0 ||
		r.Hours < 1 || r.Hours > 24 || strconv.Itoa(r.Hours) != m[1] ||
		r.Rows == nil || len(r.Rows) != 0 || len(r.Missing) != r.Hours ||
		r.Start.IsZero() || !r.Start.Equal(r.Start.Truncate(time.Hour)) ||
		r.End.Sub(r.Start) != time.Duration(r.Hours)*time.Hour {
		return false
	}
	for i, h := range r.Missing {
		if h != i+1 {
			return false
		}
	}
	return true
}
