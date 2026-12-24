package modelpass

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
)

// Candidate targets are added after workpack.ForModel. Give the same subject
// one alias across generators, rankers and readers without exposing a hash of
// an application name. Order by the already-issued IDs, never by secret names.
func seedRenamer(in Input) (renamer, error) {
	r := newRenamer(in.Pack.Pseudonyms)
	r.tokens = candidateTokens(in.Candidates)
	ordered := slices.Clone(in.Candidates)
	slices.SortFunc(ordered, func(a, b candidate.Candidate) int {
		return strings.Compare(a.ID, b.ID)
	})
	r.subjects = make(map[string]string, len(ordered))
	for _, c := range ordered {
		if _, ok := r.subjects[c.Target]; !ok {
			r.subjects[c.Target] = "subject_" + strconv.Itoa(len(r.subjects)+1)
		}
	}

	// A decoded sealed tier carries the hashing flag but no local reverse map.
	var tier workpack.ModelTier
	if raw := in.Pack.File("tier.json"); raw != nil {
		if err := json.Unmarshal(raw, &tier); err != nil {
			return renamer{}, fmt.Errorf("decode model tier settings: %w", err)
		}
	}
	if tier.HashIdentifiers || in.Pack.Pseudonyms != nil {
		r.facts = map[string]bool{}
		for _, id := range in.Pack.IDs() {
			r.facts[id] = true
		}
	}
	return r, nil
}

// Show the operator's database label and static setting names as documented.
// Unknown connection subject formats remain private even without catalog hashing.
func (r renamer) target(c candidate.Candidate) string {
	kind, _, typed := strings.Cut(c.Target, ":")
	alias := r.subjects[c.Target]
	switch {
	case typed && (kind == "application" || kind == "role" || kind == "instance"):
		return kind + ":" + alias
	case c.Generator == "connections":
		return "connection:" + alias
	case c.Generator == "config" || (c.Generator == "capacity" && kind == "database"):
		return c.Target
	case r.facts == nil && r.catalog == nil:
		return c.Target
	}
	prefix, target := "", c.Target
	if c.Generator == "capacity" && strings.HasPrefix(target, "table:") {
		prefix, target = "table:", strings.TrimPrefix(target, "table:")
	}
	// Live catalog readers may observe columns absent from the sealed pack.
	// Do not send a partly transformed target or a raw fallback name.
	masked := strings.TrimPrefix(r.hideID("catalog/name/"+target), "catalog/name/")
	parts := strings.FieldsFunc(masked, func(c rune) bool { return strings.ContainsRune(".,()", c) })
	for _, part := range parts {
		if _, ok := r.catalog[part]; !ok {
			return "object:" + alias
		}
	}
	if len(parts) == 0 {
		return "object:" + alias
	}
	return prefix + masked
}
