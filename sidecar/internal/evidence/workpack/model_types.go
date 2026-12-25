package workpack

import (
	"regexp"
	"strings"
)

// A column type in schema.json is format_type's spelling: a built-in type
// by its SQL name, any other type by its name, schema-qualified when the
// type is not on the search path (billing.invoice_state). Under
// HashIdentifiers a built-in spelling stays; any other name part becomes
// its pseudonym when the pack lists it, else "?".

// builtinTypes are the pg_catalog types (and the common extension types)
// as format_type spells them, without typmods and array brackets.
var builtinTypes = map[string]bool{
	"bigint": true, "integer": true, "smallint": true, "boolean": true, "text": true,
	"character varying": true, "character": true, `"char"`: true, "name": true,
	"double precision": true, "real": true, "numeric": true, "money": true, "bytea": true,
	"date": true, "time without time zone": true, "time with time zone": true,
	"timestamp without time zone": true, "timestamp with time zone": true,
	"interval": true, "uuid": true, "json": true, "jsonb": true, "jsonpath": true,
	"xml": true, "inet": true, "cidr": true, "macaddr": true, "macaddr8": true,
	"bit": true, "bit varying": true, "point": true, "line": true, "lseg": true,
	"box": true, "path": true, "polygon": true, "circle": true, "tsvector": true,
	"tsquery": true, "oid": true, "xid": true, "xid8": true, "cid": true, "tid": true,
	"pg_lsn": true, "pg_snapshot": true, "txid_snapshot": true, "regclass": true,
	"regtype": true, "regproc": true, "regprocedure": true, "regoper": true,
	"regoperator": true, "regconfig": true, "regdictionary": true, "regnamespace": true,
	"regrole": true, "regcollation": true, "aclitem": true, "pg_node_tree": true,
	"int4range": true, "int8range": true, "numrange": true, "tsrange": true,
	"tstzrange": true, "daterange": true, "int4multirange": true, "int8multirange": true,
	"nummultirange": true, "tsmultirange": true, "tstzmultirange": true,
	"datemultirange": true, "citext": true, "hstore": true, "ltree": true,
	"vector": true, "halfvec": true, "sparsevec": true, "geometry": true, "geography": true,
	"interval year": true, "interval month": true, "interval day": true,
	"interval hour": true, "interval minute": true, "interval second": true,
	"interval year to month": true, "interval day to hour": true,
	"interval day to minute": true, "interval day to second": true,
	"interval hour to minute": true, "interval hour to second": true,
	"interval minute to second": true,
}

// typmodRE is a type modifier: (32), (10,2), (3), (Point,4326).
var typmodRE = regexp.MustCompile(`\([^()"]*\)`)

// typeName is a column type as a hashed tier shows it.
func (ps *pseudonymizer) typeName(s string) string {
	base, arrays := s, ""
	for strings.HasSuffix(base, "[]") {
		base, arrays = base[:len(base)-2], arrays+"[]"
	}
	if builtinTypes[strings.TrimSpace(typmodRE.ReplaceAllString(base, ""))] {
		return s
	}
	parts := splitQualified(typmodRE.ReplaceAllString(base, ""))
	for i, p := range parts {
		if alias, ok := ps.lookup(p); ok {
			parts[i] = alias
		} else {
			parts[i] = "?"
		}
	}
	return strings.Join(parts, ".") + arrays
}

// splitQualified splits a possibly quoted, dotted name into its names.
func splitQualified(s string) []string {
	var parts []string
	for i := 0; i <= len(s); {
		var part string
		if i < len(s) && s[i] == '"' {
			part, i = quotedIdent(s, i)
		} else {
			j := strings.IndexByte(s[i:], '.')
			if j < 0 {
				j = len(s) - i
			}
			part, i = s[i:i+j], i+j
		}
		parts = append(parts, part)
		if i >= len(s) || s[i] != '.' {
			break
		}
		i++
	}
	return parts
}
