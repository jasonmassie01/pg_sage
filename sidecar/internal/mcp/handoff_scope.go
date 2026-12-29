package mcp

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// These reads can widen a single request to a whole database or fleet when
// an identifier disappears. Check the original keys before bindDatabase turns
// the arguments into a map. Duplicate upgrade arguments can silently switch
// the stored target. Legacy get_ledger filter:null means no filter.
func checkHandoffArguments(tool string, raw json.RawMessage) *rpcError {
	switch tool {
	case toolGetRequestStatus, toolWaitForDecision, toolGetInbox, toolGetOutcomes,
		toolWhyNot, "get_ledger", "upgrade_readiness":
		if !unambiguousFields(raw, tool == "get_ledger") {
			return failure(codeInvalidParams, "invalid arguments: supply each lowercase "+
				"field once and omit unused fields")
		}
	}
	return nil
}

var handoffField = regexp.MustCompile(`^[a-z_]+$`)

func unambiguousFields(raw json.RawMessage, allowNullFilter bool) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok || seen[key] || !handoffField.MatchString(key) {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
		if string(value) == "null" && (key != "filter" || !allowNullFilter) {
			return false
		}
		if key == "database" || key == "evidence_id" || key == "evidence" {
			var id string
			if json.Unmarshal(value, &id) != nil || strings.TrimSpace(id) == "" {
				return false
			}
		}
	}
	end, err := dec.Token()
	return err == nil && end == json.Delim('}') && dec.InputOffset() == int64(len(raw))
}
