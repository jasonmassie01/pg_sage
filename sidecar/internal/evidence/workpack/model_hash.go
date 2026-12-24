package workpack

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// HashIdentifiers (evid-02c): every schema, table, index and column name
// the local tier lists becomes t_<10 hex> of HMAC-SHA256(key, name), in
// structured fields, evidence ids and SQL text alike. Names are compared
// exactly, so two that differ only in case get different pseudonyms; an
// unquoted token of SQL text that names none exactly is folded to lower
// case first, as PostgreSQL reads it. The
// key is per install (LoadOrCreatePseudonymKey), so a name has the same
// pseudonym in every pack and across encryption-key rotations. Family ids
// and plan fingerprints, unkeyed digests of names, are hidden the same way
// (model_digest.go), and so are a plan's CTE and function names. A column
// type keeps a built-in spelling only (model_types.go).

// nameKeys hold one name; qualifiedKeys "schema.name" or a bare name.
// Column names also come from schema.json's columns (collectNames).
var (
	nameKeys = map[string]bool{"schema": true, "index": true, "column": true,
		"Schema": true, "Relation Name": true, "Index Name": true, "CTE Name": true,
		"Function Name": true}
	qualifiedKeys = map[string]bool{"table": true, "relations": true}
)

// hashSkip are keys whose values are fixed words, times or hashes.
var hashSkip = map[string]bool{"format": true, "status": true, "scans_status": true,
	"plan": true, "order": true, "unit": true, "timezone": true, "granularity": true,
	"captured_at": true, "pg_version": true, "platform": true,
	"method": true, "kind": true, "type": true, "command": true, "source": true,
	"Node Type": true, "error_class": true, "day": true, "queryid": true,
	"subject_kind": true, "confirmed_at": true, "expires_at": true}

// collectNames lists every identifier the local tier's structured fields
// name.
func collectNames(trees map[string]any) map[string]bool {
	names := map[string]bool{}
	add := func(s string, qualified bool) {
		if schema, rel, ok := strings.Cut(s, "."); qualified && ok {
			add2(names, schema)
			add2(names, rel)
			return
		}
		add2(names, s)
	}
	var walk func(v any, key string, subjectKind string)
	walk = func(v any, key, subjectKind string) {
		switch x := v.(type) {
		case map[string]any:
			kind, _ := x["subject_kind"].(string)
			// Index facts store the raw table separately from its schema.
			if table, ok := x["table"].(string); ok && x["schema"] != nil {
				add2(names, table)
			}
			for k, e := range x {
				walk(e, k, kind)
			}
		case []any:
			for _, e := range x {
				walk(e, key, subjectKind)
			}
		case string:
			switch {
			case nameKeys[key]:
				add(x, false)
			case qualifiedKeys[key]:
				add(x, true)
			case key == "subject" && subjectKind != "database":
				add(x, true)
			}
		}
	}
	for _, tree := range trees {
		walk(tree, "", "")
	}
	for _, t := range objects(trees[fileSchema], "tables") {
		for _, c := range objects(t, "columns") {
			if n, ok := c["name"].(string); ok {
				add2(names, n)
			}
		}
	}
	return names
}

func add2(names map[string]bool, s string) {
	if s != "" && s != "*" {
		names[s] = true
	}
}

// pseudonymizer replaces names; out maps each pseudonym it used back.
type pseudonymizer struct {
	section string
	key     []byte
	names   map[string]bool
	out     map[string]string
	byName  map[string]string
}

func newPseudonymizer(key []byte, names map[string]bool) *pseudonymizer {
	return &pseudonymizer{key: key, names: names, out: map[string]string{}}
}

// name is n's pseudonym.
func (ps *pseudonymizer) name(n string) string {
	mac := hmac.New(sha256.New, ps.key)
	mac.Write([]byte(n))
	p := "t_" + hex.EncodeToString(mac.Sum(nil))[:10]
	ps.out[p] = n
	return p
}

// ModelEvidenceID rewrites a local evidence link using the names already
// pseudonymized in the model tier. byName maps local names to pseudonyms.
func ModelEvidenceID(id string, byName map[string]string) string {
	if len(byName) == 0 {
		return id
	}
	return (&pseudonymizer{byName: byName}).id(id)
}

func (ps *pseudonymizer) lookup(n string) (string, bool) {
	if ps.byName != nil {
		p, ok := ps.byName[n]
		return p, ok
	}
	if ps.names[n] {
		return ps.name(n), true
	}
	return "", false
}

// walk replaces names in every string value of v (map keys are fixed
// words and stay).
func (ps *pseudonymizer) walk(v any, key string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = ps.walk(e, k)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = ps.walk(e, key)
		}
		return x
	case string:
		switch {
		case ps.section == fileTexts && key == "text",
			ps.section == fileIndexes && key == "definition",
			ps.section == fileSchema && (key == "indexes" || key == "constraints" ||
				key == "partition_key"):
			return ps.sqlText(x)
		case key == "fingerprint":
			return ps.fingerprint(x)
		case ps.section == fileSchema && key == "type":
			return ps.typeName(x)
		case hashSkip[key]:
			return x
		case key == "id", key == "family":
			return ps.id(x)
		case nameKeys[key], qualifiedKeys[key], key == "name", key == "subject",
			key == "duplicate_of", key == "prefix_of":
			return ps.catalogName(x)
		}
		return ps.text(x)
	}
	return v
}

// id hashes the key part of section/kind/key; the section and kind stay.
func (ps *pseudonymizer) id(s string) string {
	parts := strings.SplitN(s, "/", 3)
	if len(parts) < 3 {
		return s
	}
	return parts[0] + "/" + parts[1] + "/" + ps.catalogName(parts[2])
}

// Catalog fields and evidence keys use raw names, even for identifiers
// requiring SQL quotes. Keep the SQL tokenizer for quoted or unknown input.
func (ps *pseudonymizer) catalogName(s string) string {
	if p, ok := ps.rawName(s, 3); ok {
		return p
	}
	return ps.text(s)
}

// Match at most schema, relation and column. Prefer a whole known name,
// then the longest known prefix. A dot may belong to the name itself.
func (ps *pseudonymizer) rawName(s string, parts int) (string, bool) {
	if p, ok := ps.lookup(s); ok {
		return p, true
	}
	const maxIdentifierBytes = 63
	if parts <= 1 || len(s) > parts*(maxIdentifierBytes+1)-1 {
		return "", false
	}
	for i := min(len(s)-1, maxIdentifierBytes); i > 0; i-- {
		if s[i] != '.' || (!ps.names[s[:i]] && ps.byName[s[:i]] == "") {
			continue
		}
		if rest, ok := ps.rawName(s[i+1:], parts-1); ok {
			return ps.bare(s[:i]) + "." + rest, true
		}
	}
	return "", false
}

// text replaces every whole-token name, bare (case-folded) or
// double-quoted (exact).
func (ps *pseudonymizer) text(s string) string {
	return ps.replaceNames(s, false)
}

// Without a trusted SQL scanner only emit known aliases, never pass through
// any part of the original SQL. Other free text keeps its surrounding prose.
func (ps *pseudonymizer) replaceNames(s string, aliasesOnly bool) string {
	var b strings.Builder
	if aliasesOnly && s != "" {
		b.WriteString("SQL omitted")
	}
	for i := 0; i < len(s); {
		start := i
		var alias string
		switch c := s[i]; {
		case c == '"':
			inner, end := quotedIdent(s, i)
			alias, _ = ps.lookup(inner)
			i = end
		case isIdentByte(c):
			for i < len(s) && isIdentByte(s[i]) {
				i++
			}
			alias, _ = ps.lookupBare(s[start:i])
		default:
			i++
		}
		if alias != "" {
			if aliasesOnly {
				b.WriteByte(' ')
			}
			b.WriteString(alias)
		} else if !aliasesOnly {
			b.WriteString(s[start:i])
		}
	}
	return b.String()
}

// bare is an unquoted token's replacement: the name it spells exactly
// (as evidence ids and structured fields write it), else the name it folds
// to, as PostgreSQL folds an unquoted identifier to lower case (FROM
// Public.ORDERS reads public.orders), else the token itself.
func (ps *pseudonymizer) bare(tok string) string {
	if p, ok := ps.lookupBare(tok); ok {
		return p
	}
	return tok
}

func (ps *pseudonymizer) lookupBare(tok string) (string, bool) {
	if p, ok := ps.lookup(tok); ok {
		return p, true
	}
	return ps.lookup(foldASCII(tok))
}

// foldASCII lower-cases A-Z only, as PostgreSQL's downcase_identifier
// does for an unquoted identifier in a multi-byte encoding.
func foldASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// quotedIdent reads the double-quoted identifier at i ("" is one quote):
// its name and the index after it.
func quotedIdent(s string, i int) (string, int) {
	var inner strings.Builder
	j := i + 1
	for j < len(s) {
		if s[j] == '"' {
			if j+1 < len(s) && s[j+1] == '"' {
				inner.WriteByte('"')
				j += 2
				continue
			}
			return inner.String(), j + 1
		}
		inner.WriteByte(s[j])
		j++
	}
	return inner.String(), j
}

func isIdentByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '$' || c >= 0x80
}
