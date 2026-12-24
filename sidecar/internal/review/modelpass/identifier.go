package modelpass

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

var (
	// Match a whole token, including adjacent identifier characters, before
	// checking its provenance. A sentence-final period is punctuation.
	objectToken   = regexp.MustCompile(`[\pL\pN\pM_$.]+`)
	qualifiedName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_$]*\.[a-zA-Z_][a-zA-Z0-9_$]*$`)
)

// Mask only an exact, qualified object name from a cited, in-scope record.
// Preserve length for claimShape. Never use arbitrary values, predictions, query
// IDs or SQL as names. The original string still drives observation matching.
func (c *checker) maskObjects(text string, cited []agentloop.Evidence) string {
	names := map[string]bool{}
	for _, e := range cited {
		if name := c.citedObject(e); qualifiedName.MatchString(name) {
			names[name] = true
		}
	}
	if len(names) == 0 {
		return text
	}
	return objectToken.ReplaceAllStringFunc(text, func(token string) string {
		if names[strings.TrimSuffix(token, ".")] {
			return strings.Repeat("_", len(token))
		}
		return token
	})
}

func (c *checker) citedObject(e agentloop.Evidence) string {
	if id, ok := strings.CutPrefix(e.ID, candidatePrefix); ok {
		var v candidateView
		if id == "" || (c.scope != nil && id != c.candidateID) ||
			json.Unmarshal([]byte(e.Text), &v) != nil || v.ID != c.token(id) {
			return ""
		}
		for _, prefix := range []string{"table/av/", "index/idx/"} {
			fact := prefix + v.Target
			if c.known[id][fact] && slices.Contains(v.EvidenceIDs, fact) {
				return v.Target
			}
		}
		return ""
	}
	if c.scope != nil && !c.scope[e.ID] {
		return ""
	}
	if idx, ok := citedIndex(e); ok {
		return idx.Schema + "." + idx.Index
	}
	body, ok := strings.CutPrefix(e.Text, e.ID+" ")
	var av struct{ ID, Table string }
	if ok && strings.HasPrefix(e.ID, "table/av/") &&
		json.Unmarshal([]byte(body), &av) == nil && av.ID == e.ID && "table/av/"+av.Table == e.ID {
		return av.Table
	}
	return ""
}
