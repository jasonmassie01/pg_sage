package upgradecheck

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

const objects19Key = "pg19_objects"
const databaseOIDKind = "database_oid"

func databaseOID19Action(name string) string {
	return fmt.Sprintf("Have an operator review source database %q because its OID 5 conflicts "+
		"with postgres on the PostgreSQL 19 target, then rehearse pg_upgrade on a fresh copy.", name)
}

const cast19Action = "Custom casts between uuid and bytea conflict during restore. " +
	"Check dependencies before removing conflicts on the source copy. " +
	"Test native casts on the PostgreSQL 19 target."

const network19Action = "Before pg_upgrade copies the data, replace affected btree_gist " +
	"network indexes. First test native inet_ops with your queries and constraints on a copy. " +
	"REINDEX cannot change the operator class."

const databaseState19Action = "On the copy, keep template0 closed to connections. " +
	"For every other database, resolve any invalid state (datconnlimit = -2) and verify " +
	"that connections are allowed. Rerun pg_upgrade --check."

// These native casts first exist in PG19. Either direction in a source
// database can collide at restore even when pg_upgrade --check succeeded.
const casts19SQL = Tag + `SELECT CASE WHEN castsource = 'pg_catalog.uuid'::regtype
 THEN 'uuid to bytea' ELSE 'bytea to uuid' END, count(*) OVER ()
 FROM pg_catalog.pg_cast
 WHERE (castsource, casttarget) IN (
 ('pg_catalog.uuid'::regtype, 'pg_catalog.bytea'::regtype),
 ('pg_catalog.bytea'::regtype, 'pg_catalog.uuid'::regtype))
 ORDER BY castsource, casttarget LIMIT $1`

// Inspect every key, including expressions. A native GiST inet_ops key
// works even in databases with btree_gist installed. Count an index once.
const network19SQL = Tag + `WITH broken AS (
 SELECT DISTINCT i.indexrelid
 FROM pg_catalog.pg_opclass oc
 JOIN pg_catalog.pg_am am ON am.oid = oc.opcmethod
 JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_opclass'::regclass
   AND d.objid = oc.oid AND d.deptype = 'e'
   AND d.refclassid = 'pg_catalog.pg_extension'::regclass
 JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid
 JOIN pg_catalog.pg_index i ON oc.oid = ANY(i.indclass)
 WHERE e.extname = 'btree_gist' AND am.amname = 'gist'
   AND oc.opcintype IN ('pg_catalog.inet'::regtype, 'pg_catalog.cidr'::regtype)
)
SELECT pg_catalog.format('%I.%I', n.nspname, c.relname), count(*) OVER ()
 FROM broken b JOIN pg_catalog.pg_class c ON c.oid = b.indexrelid
 JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relpersistence <> 't'
 ORDER BY n.nspname, c.relname LIMIT $1`

// Shared catalogs need only identifiers, not names that contain line
// breaks. OIDs let an operator look up the exact object on this source.
const encodings19SQL = Tag + `SELECT oid::text, count(*) OVER ()
 FROM pg_catalog.pg_database WHERE pg_catalog.pg_encoding_to_char(encoding) = 'MULE_INTERNAL'
 ORDER BY oid LIMIT $1`

const databaseNames19SQL = Tag + `SELECT oid::text, count(*) OVER ()
 FROM pg_catalog.pg_database WHERE datname::text ~ '[\r\n]' ORDER BY oid LIMIT $1`

// Only -2 marks a database invalid. pg_upgrade checks template0 by name
// and considers just datallowconn there, regardless of its OID or template flag.
const databaseOpen19SQL = `(datallowconn AND (datname = 'template0' OR datconnlimit <> -2))`

// template0 must be closed, so true = true blocks an open template0.
// Every other database must be open, so false = false blocks a closed or invalid one.
const databaseStateConflict19SQL = `((datname = 'template0') = ` + databaseOpen19SQL + `)`

const databaseState19SQL = Tag + `SELECT oid::text, count(*) OVER ()
 FROM pg_catalog.pg_database WHERE ` + databaseStateConflict19SQL + `
 ORDER BY pg_database.oid LIMIT $1`

// A fresh target already has postgres at OID 5 during schema restore.
// A database named postgres at another OID is harmless on its own.
const databaseOID19SQL = Tag + `SELECT datname::text, count(*) OVER ()
 FROM pg_catalog.pg_database WHERE oid = 5 AND datname <> 'postgres' LIMIT $1`

const tablespaceNames19SQL = Tag + `SELECT oid::text, count(*) OVER ()
 FROM pg_catalog.pg_tablespace WHERE spcname::text ~ '[\r\n]' ORDER BY oid LIMIT $1`

type objectRisk struct {
	kind, query, action string
}

func (risk objectRisk) readFailure() string {
	switch risk.kind {
	case "database_state":
		return "Could not check database connection state."
	case databaseOIDKind:
		return "Could not check for a conflict with the target postgres database at OID 5."
	default:
		return "Could not check " + risk.kind + " conflicts."
	}
}

func objects19(ctx context.Context, tx pgx.Tx, in input) *Check {
	if in.src.major < 14 || in.src.major >= 19 ||
		in.target.Major != 19 || in.target.Method != PGUpgrade {
		return nil
	}
	c := Check{ID: objects19Key, Title: "Objects that block PostgreSQL 19",
		Status: Pass}
	groups := [][]Row{}
	for _, risk := range []objectRisk{
		{"cast", casts19SQL, cast19Action},
		{"btree_gist", network19SQL, network19Action},
		{"encoding", encodings19SQL,
			"Plan a dump and restore for databases using MULE_INTERNAL."},
		{"database", databaseNames19SQL, "Remove line breaks from database names."},
		{"database_state", databaseState19SQL, databaseState19Action},
		{databaseOIDKind, databaseOID19SQL, ""},
		{"tablespace", tablespaceNames19SQL, "Remove line breaks from tablespace names."},
	} {
		rows, total, err := readPart(ctx, tx, []string{"object"}, risk.query)
		if err != nil {
			c.gap(risk.readFailure(), err)
			continue
		}
		switch risk.kind {
		case "database_state":
			c.DatabaseStateChecked = true
		case databaseOIDKind:
			c.DatabaseOIDChecked = true
		}
		if total > 0 {
			c.recordRisk(risk, rows, total)
			groups = append(groups, rows)
		}
	}
	c.Rows = sampleSources(groups...)
	if c.Status == Pass {
		c.Reason = "No conflicting casts or network keys in this database. " +
			"Shared catalogs showed no encoding, name, OID 5 or connection state conflicts."
	} else if c.Totals[databaseOIDKind] > 0 {
		c.Reason += " Check casts and network keys in each database."
	} else {
		c.Reason += " Check casts and network keys in each database and rehearse on a full copy."
	}
	return &c
}

func (c *Check) recordRisk(risk objectRisk, rows []Row, total int) {
	c.Status = Block
	c.Total += total
	if c.Totals == nil {
		c.Totals = make(map[string]int)
	}
	c.Totals[risk.kind] = total
	for _, row := range rows {
		row["kind"] = risk.kind
		if risk.kind == databaseOIDKind {
			risk.action = databaseOID19Action(row["object"])
			row["object"], row["oid"] = strconv.Quote(row["object"]), "5"
		}
	}
	if c.Reason != "" {
		c.Reason += " "
	}
	c.Reason += risk.action
}

func (r Report) objectBlockers(out *BlockerSection) {
	c := r.PG19Objects
	if c == nil {
		return
	}
	if c.Incomplete || c.SQLState != "" || c.Status != Block &&
		(c.Status != Pass || c.Total != 0 || len(c.Rows) != 0) {
		out.Unknown = append(out.Unknown, objects19Key)
	}
	if c.Status == Block {
		out.Items = append(out.Items, Blocker{Check: objects19Key,
			Title: c.Title, Reason: c.Reason, Total: c.Total})
	}
}
