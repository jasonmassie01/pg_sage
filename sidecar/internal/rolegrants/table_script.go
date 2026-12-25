package rolegrants

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// ScriptOptions defaults to the exact missing privileges in this database.
// Only opt in to ServerWide after reviewing privileges in every database.
type ScriptOptions struct {
	ServerWide bool
	Schema     string
}

func (x TableRead) Script(o ScriptOptions) (grant, takeBack string) {
	if x.Replica || x.Missing == 0 || !copyableName(x.Role) || strings.EqualFold(x.Role, "public") {
		return "", ""
	}
	role := sqlident.Role(x.Role)
	if o.ServerWide {
		if x.Version < 140000 {
			return "", ""
		}
		grant = "-- This allows reading all tables in every database on the server.\n"
		clause := ""
		if x.Version >= 160000 {
			clause = " WITH INHERIT TRUE"
		} else if !x.Inherit {
			grant += "-- INHERIT changes access through every role membership.\n"
			grant += "ALTER ROLE " + role + " INHERIT;\n"
			takeBack = "ALTER ROLE " + role + " NOINHERIT;\n"
		}
		grant += "GRANT pg_read_all_data TO " + role + clause + ";\n"
		takeBack = "REVOKE pg_read_all_data FROM " + role + ";\n" + takeBack
	} else {
		grant, takeBack = x.targetedGrants(role, o.Schema)
	}
	if x.Hidden > 0 && grant != "" {
		grant += fmt.Sprintf("-- %d tables still hide statistics due to row security.\n", x.Hidden)
	}
	return grant, takeBack
}

// Reject clipboard line breaks and control characters, including terminal escapes.
func copyableName(s string) bool {
	return s != "" && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (x TableRead) targetedGrants(role, schema string) (string, string) {
	var grant, undo strings.Builder
	seen := map[string]bool{}
	emit := func(what string) {
		fmt.Fprintf(&grant, "GRANT %s TO %s;\n", what, role)
		fmt.Fprintf(&undo, "REVOKE %s FROM %s;\n", what, role)
	}
	if x.Missing > tableReadCap {
		fmt.Fprintf(&grant, "-- First %d missing tables only. Check again after these grants.\n", tableReadCap)
	}
	for _, t := range x.NoSelect {
		if schema != "" && schema != t.Schema {
			continue
		}
		if !copyableName(t.Name) || !copyableName(t.Schema) || !copyableName(t.Owner) {
			return "", ""
		}
		if !t.Usage && !seen[t.Schema] {
			grant.WriteString("-- Run as schema owner.\n")
			emit("USAGE ON SCHEMA " + sqlident.Ident(t.Schema))
			seen[t.Schema] = true
		}
		if !t.Select {
			fmt.Fprintf(&grant, "-- Table owner %s\n", sqlident.Role(t.Owner))
			emit("SELECT ON TABLE " + sqlident.Qualified(t.Schema, t.Name))
		}
	}
	return grant.String(), undo.String()
}
