package modelpass

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/sre"
)

// Per-index measurements are restricted to a single observed value. In particular,
// prediction fields, SQL, historical values and other indexes cannot supply it.
// Derived measurements belong to the typed readers, never free-form prose.
var (
	observation = regexp.MustCompile(
		`^([A-Za-z_][A-Za-z_0-9.$]*|[Tt]wo indexes) (?:had|has|is|holds) ` +
			`(0|[1-9][0-9]*) (scans|bytes)(?: in the window)?\.?$`)
	errUnsupportedObservation = errors.New("no matching cited observation for this subject and metric")
)

type measuredIndex struct {
	ID     string          `json:"id"`
	Schema string          `json:"schema"`
	Index  string          `json:"index"`
	Scans  json.RawMessage `json:"scans"`
	Bytes  json.RawMessage `json:"size_bytes"`
}

func citedIndex(e agentloop.Evidence) (measuredIndex, bool) {
	var idx measuredIndex
	body, ok := strings.CutPrefix(e.Text, e.ID+" ")
	if !ok || !strings.HasPrefix(e.ID, "index/idx/") ||
		json.Unmarshal([]byte(body), &idx) != nil {
		return idx, false
	}
	return idx, idx.ID == e.ID && e.ID == "index/idx/"+idx.Schema+"."+idx.Index
}

func (c *checker) ground(text string, cited []agentloop.Evidence) error {
	numbers := text
	if strings.IndexFunc(text, unicode.IsNumber) >= 0 {
		numbers = c.maskObjects(text, cited)
	}
	if err := sre.GroundClaim(numbers, cited); err != nil {
		return err
	}
	if strings.IndexFunc(numbers, unicode.IsNumber) < 0 {
		if err := c.checkReversibility(numbers, cited); err != nil {
			return err
		}
		if err := c.checkPrediction(text); err != nil {
			return err
		}
		if err := checkCoverageHours(text, cited); err != nil {
			return err
		}
		if err := c.checkCallTrends(text, cited); err != nil {
			return err
		}
		return checkZeroStart(text, cited)
	}
	if c.observedSnapshot(text, cited) {
		return nil
	}
	return c.checkIndexObservation(text, cited)
}

func (c *checker) checkIndexObservation(text string, cited []agentloop.Evidence) error {
	m := observation.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return errUnsupportedObservation
	}
	subject, value, unit := m[1], m[2], m[3]
	pair := strings.EqualFold(subject, "two indexes")
	if pair && (unit != "scans" || c.scope != nil) {
		return errUnsupportedObservation
	}
	matched := map[string]bool{}
	for _, e := range cited {
		idx, ok := citedIndex(e)
		if !ok {
			continue
		}
		if !pair && subject != "it" && subject != idx.Index && subject != idx.Schema+"."+idx.Index {
			continue
		}
		if c.scope != nil && !c.scope[e.ID] {
			return errUnsupportedObservation
		}
		metric := idx.Scans
		if unit == "bytes" {
			metric = idx.Bytes
		}
		if string(metric) != value {
			return errUnsupportedObservation
		}
		matched[e.ID] = true
	}
	if (pair && len(matched) == 2) || (!pair && len(matched) == 1) {
		return nil
	}
	return errUnsupportedObservation
}

// A candidate citation cannot borrow measurements from another recommendation.
func (c *checker) forCandidate(id string, in []agentloop.Claim, argument string) (
	[]agentloop.Claim, string) {
	c.scope, c.candidateID = c.known[id], id
	kept := c.claims(in)
	text := c.prose(argument, kept)
	c.scope, c.candidateID = nil, ""
	return kept, text
}
