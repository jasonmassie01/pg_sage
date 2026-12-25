package api

import (
	"encoding/json"
	"strings"
)

// encoding/json accepts duplicate fields (last value wins) and aliases
// differing only by case. The review has just three levels of containers:
// the object, its targets array and a target object. Reject ambiguous input
// at any level before decoding it into typed fields.
func unambiguousReview(dec *json.Decoder, depth int) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	d, ok := token.(json.Delim)
	if !ok {
		return true
	}
	if depth >= 3 {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		if d == '{' {
			raw, err := dec.Token()
			key, ok := raw.(string)
			if err != nil || !ok || seen[key] || key != strings.ToLower(key) {
				return false
			}
			seen[key] = true
		}
		if !unambiguousReview(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}
