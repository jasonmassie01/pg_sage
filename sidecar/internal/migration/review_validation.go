package migration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// VALIDATE takes SHARE UPDATE EXCLUSIVE even when there is no scan.
// Read the constraint, its table and conflicts together. conenforced first
// appears in PG18. Missing enforcement evidence on newer servers is unsafe.
const validationSQL = `
/* pg_sage */ SELECT CASE
 WHEN current_setting('server_version_num')::int / 10000 <> $4::int THEN 'version'
 WHEN pg_catalog.pg_is_in_recovery() OR current_setting('default_transaction_read_only')::bool
   OR ($5::bool AND current_setting('transaction_read_only')::bool) THEN 'readonly'
 WHEN $5::bool AND EXISTS (SELECT FROM pg_catalog.pg_cursors WHERE name <> '') THEN 'cursor'
 WHEN t.relkind <> 'r' OR t.relisshared OR n.nspname IN ('pg_catalog','information_schema')
   THEN 'kind'
 WHEN t.relispartition OR EXISTS (SELECT FROM pg_catalog.pg_inherits
   WHERE inhrelid = t.oid OR inhparent = t.oid) THEN 'tree'
 WHEN k.oid IS NULL THEN 'missing'
 WHEN k.contype NOT IN ('c','f','n') THEN 'unsupported'
 WHEN NOT coalesce((pg_catalog.to_jsonb(k)->>'conenforced')::bool, $4::int < 18)
   THEN 'disabled'
 WHEN NOT k.convalidated THEN k.contype::text
 WHEN EXISTS (SELECT FROM pg_catalog.pg_trigger WHERE tgrelid = t.oid AND tgdeferrable)
   AND EXISTS (SELECT FROM pg_catalog.pg_locks WHERE pid = pg_backend_pid()
     AND relation = t.oid AND locktype = 'relation' AND mode = 'RowExclusiveLock')
   THEN 'deferred'
 WHEN EXISTS (SELECT FROM pg_catalog.pg_event_trigger
   WHERE evtenabled <> 'D' AND (evttags IS NULL OR 'ALTER TABLE' = ANY(evttags))
     AND evtevent IN ('ddl_command_start','ddl_command_end')) THEN 'trigger'
 WHEN EXISTS (SELECT FROM pg_catalog.pg_locks l WHERE l.relation = t.oid
   AND l.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
   AND l.pid IS DISTINCT FROM pg_backend_pid()
   AND l.locktype = 'relation' AND l.mode IN ('ShareUpdateExclusiveLock','ShareLock',
     'ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock')) THEN 'busy'
 ELSE 'valid' END, n.nspname::text
FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
LEFT JOIN pg_catalog.pg_constraint k ON k.conrelid = t.oid AND k.conname = $3
WHERE t.relname = $2 AND
  CASE WHEN $1::text = '' THEN $5::bool AND pg_catalog.pg_table_is_visible(t.oid)
       WHEN $1::text = 'pg_temp' THEN n.oid = pg_catalog.pg_my_temp_schema()
       ELSE n.nspname::text = $1 AND t.relpersistence <> 't' END`

// A rule can cover several subcommands. Match the complete shape and check
// the original names before PostgreSQL can shorten them to the same prefix.
func validationName(st ClassifiedStatement) string {
	w := scriptWords(st.Statement)
	if !w.take("alter", "table") {
		return ""
	}
	w.take("if", "exists")
	w.take("only")
	c := st.Classifications[0]
	if len(w) == 6 && w[1] == "." && sqlident.Unquote(w[0]) == c.SchemaName {
		w = w[2:]
	} else if c.SchemaName != "" {
		return ""
	}
	if len(w) != 4 || sqlident.Unquote(w[0]) != c.TableName ||
		w[1] != "validate" || w[2] != "constraint" {
		return ""
	}
	name := sqlident.Unquote(w[3])
	if len(name) > 63 || len(c.TableName) > 63 || len(c.SchemaName) > 63 {
		return ""
	}
	return name
}

func (ra *RiskAssessor) reviewValidation(ctx context.Context, st ClassifiedStatement,
	s *StatementReview, version int) error {
	if !ra.live() || !parserAvailable || s.Status != StatementKnown ||
		(s.Note != "" && s.Note != qualifyTargetNote) ||
		s.GuardedRewrite != "" || version < 140000 || version >= 200000 ||
		len(st.Classifications) != 1 || len(s.Hazards) != 1 ||
		s.Hazards[0].RuleID != "ddl_validate_constraint" || s.Verdict != VerdictReview {
		return nil
	}
	h, c := &s.Hazards[0], st.Classifications[0]
	name := validationName(st)
	if name == "" {
		h.Description = "The table or constraint name cannot be checked in this form."
		h.SafeAlternative = "Check one validation at a time with exact schema and object names."
		return nil
	}
	q := ra.catalog()
	// The pooled reader's own read-only transaction is not the caller's.
	pinned := false
	switch q.(type) {
	case pgx.Tx, *pgx.Conn, *pgxpool.Conn:
		pinned = true
	}
	if !pinned && (c.SchemaName == "pg_temp" || c.SchemaName == "") {
		h.Description = "This schema depends on the session that will run the change."
		h.SafeAlternative = "Name the schema or check the target in that session."
		return nil
	}
	var state, schema string
	err := q.QueryRow(ctx, validationSQL, c.SchemaName, c.TableName, name,
		serverMajor(version), pinned).Scan(&state, &schema)
	if errors.Is(err, pgx.ErrNoRows) {
		state = "table"
	} else if err != nil {
		h.Description = "The constraint catalog could not be read."
		h.SafeAlternative = "Retry the catalog check before validation."
		return err
	} else if c.SchemaName == "" {
		h.Table = qualifiedTable(schema, c.TableName)
	}
	if state != "valid" {
		h.Description, h.SafeAlternative = validationAdvice(state)
		return nil
	}
	s.Annotations = append(s.Annotations, Annotation{RuleID: h.RuleID, Table: h.Table,
		LockLevel: h.LockLevel, Description: "The constraint is already valid and enforced.",
		SafeAlternative: "Skip this step. Repeating it takes a maintenance lock without a scan."})
	s.Verdict, s.Hazards = VerdictSafe, []Hazard{}
	return nil
}

func validationAdvice(state string) (string, string) {
	switch state {
	case "version":
		return "The target version differs from the server.", "Check against the actual target."
	case "readonly":
		return "The server or transaction is read-only.", "Recheck in a writable transaction."
	case "cursor":
		return "An open cursor may still use the table.", "Close the cursor and recheck."
	case "kind":
		return "The target is not an ordinary user table.", "Check the target relation type."
	case "tree":
		return "This table participates in inheritance or partitioning.",
			"Check the constraint on each affected table."
	case "table":
		return "The table was not found.", "Verify the schema and table names."
	case "missing":
		return "The constraint was not found on this table.",
			"Check its name and whether the earlier migration finished."
	case "unsupported":
		return "VALIDATE does not apply to unique, primary key or exclusion constraints.",
			"Check the constraint type and remove this validation step."
	case "disabled":
		return "The constraint is not enforced.",
			"Check the rows and plan enforcement before validation."
	case "n":
		return "Existing rows have not been checked for NULLs.",
			"Find and repair NULL values before validating with a short lock timeout."
	case "f":
		return "Existing references have not been validated.",
			"Check for missing parent rows and repair them before validation."
	case "c":
		return "The CHECK constraint is unvalidated for existing rows.",
			"Find rows where the check is false and repair them before validation."
	case "deferred":
		return "A write lock on this table may have pending deferred checks.",
			"Finish the pending checks and recheck in a fresh transaction."
	case "trigger":
		return "An event trigger can run during ALTER TABLE.", "Review its effects first."
	case "busy":
		return "A conflicting lock is held or queued.",
			"Let the competing work finish and recheck before validating."
	default:
		return "Constraint state is unknown.", "Check the catalog before validation."
	}
}
