package firstlook

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/pgversion"
)

// Every first-look statement reads only the system catalog and the
// statistics views, is bounded by a LIMIT, and carries this tag so its cost
// is visible in pg_stat_statements (the perf gate checks it).
const tag = "/* pg_sage first_look */ "

// userSchemas excludes system schemas and pg_sage's own.
const userSchemas = `n.nspname NOT IN ('pg_catalog', 'information_schema', 'sage')
  AND n.nspname !~ '^pg_toast' AND n.nspname !~ '^pg_temp'`

// Row bounds per catalog read.
const (
	maxIndexRows    = 100000
	maxFKRows       = 50000
	maxSequenceRows = 50000
	maxBloatRows    = 200
	maxSchemaRows   = 500
)

const relationsSQL = tag + `SELECT count(*)::int FROM pg_catalog.pg_class`

const statsWindowSQL = tag + `SELECT (SELECT stats_reset FROM pg_catalog.pg_stat_database
  WHERE datname = current_database()), pg_catalog.pg_postmaster_start_time()`

func readStatsWindow(ctx context.Context, tx pgx.Tx) (StatsWindow, error) {
	var reset *time.Time
	var started time.Time
	if err := tx.QueryRow(ctx, statsWindowSQL).Scan(&reset, &started); err != nil {
		return StatsWindow{}, fmt.Errorf("read statistics window: %w", err)
	}
	if reset != nil {
		return StatsWindow{Since: *reset, Source: "stats_reset", Known: true}, nil
	}
	return StatsWindow{Since: started, Source: "server_start", Known: true}, nil
}

const foreignKeysSQL = tag + `SELECT con.conname::text, n.nspname::text, t.relname::text,
  con.conrelid, con.conkey,
  ARRAY(SELECT a.attname::text FROM unnest(con.conkey) WITH ORDINALITY k(attnum, ord)
        JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
        ORDER BY k.ord),
  rn.nspname::text || '.' || rt.relname::text, t.reltuples::float8, t.relkind = 'p'
FROM pg_catalog.pg_constraint con
JOIN pg_catalog.pg_class t ON t.oid = con.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
JOIN pg_catalog.pg_class rt ON rt.oid = con.confrelid
JOIN pg_catalog.pg_namespace rn ON rn.oid = rt.relnamespace
WHERE con.contype = 'f' AND con.conparentid = 0 AND ` + userSchemas + `
ORDER BY con.oid
LIMIT $1`

func readForeignKeys(ctx context.Context, tx pgx.Tx) ([]ForeignKey, error) {
	rows, err := tx.Query(ctx, foreignKeysSQL, maxFKRows)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	defer rows.Close()
	var out []ForeignKey
	for rows.Next() {
		var fk ForeignKey
		if err := rows.Scan(&fk.Name, &fk.Schema, &fk.Table, &fk.TableOID, &fk.Columns,
			&fk.ColumnNames, &fk.RefTable, &fk.TableRows, &fk.Partitioned); err != nil {
			return nil, fmt.Errorf("scan foreign key: %w", err)
		}
		out = append(out, fk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return out, nil
}

const xidSQL = tag + `SELECT datname::text, age(datfrozenxid)::bigint,
  mxid_age(datminmxid)::bigint, current_setting('autovacuum_freeze_max_age')::bigint
FROM pg_catalog.pg_database WHERE datname = current_database()`

const oldestTablesSQL = tag + `SELECT n.nspname::text, c.relname::text,
  age(c.relfrozenxid)::bigint
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'm', 't') AND c.relfrozenxid <> '0'::xid
ORDER BY age(c.relfrozenxid) DESC
LIMIT 3`

func readXID(ctx context.Context, tx pgx.Tx) (XIDState, error) {
	var x XIDState
	if err := tx.QueryRow(ctx, xidSQL).Scan(&x.Database, &x.DatFrozenXIDAge,
		&x.DatMinMXIDAge, &x.FreezeMaxAge); err != nil {
		return x, fmt.Errorf("read transaction ID horizon: %w", err)
	}
	rows, err := tx.Query(ctx, oldestTablesSQL)
	if err != nil {
		return x, fmt.Errorf("read oldest tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var t TableAge
		if err := rows.Scan(&t.Schema, &t.Table, &t.Age); err != nil {
			return x, fmt.Errorf("scan oldest table: %w", err)
		}
		x.OldestTables = append(x.OldestTables, t)
	}
	return x, rows.Err()
}

const sequencePageSize = 1000

const sequenceFrom = `
FROM pg_catalog.pg_sequence sq
JOIN pg_catalog.pg_class sc ON sc.oid = sq.seqrelid
JOIN pg_catalog.pg_namespace n ON n.oid = sc.relnamespace
WHERE ` + userSchemas

const orderedSequences = sequenceFrom + `
ORDER BY n.nspname::text, sc.relname::text, sq.seqrelid
LIMIT $1`

// NULL means even the unfiltered catalog fits in one statement. Otherwise
// select the bounded OID list once in report order, including never-used rows.
// The OID breaks collation ties without a name cursor or repeated full sorts.
const sequenceIDsSQL = tag + `SELECT CASE WHEN EXISTS (
  SELECT 1 FROM pg_catalog.pg_sequence LIMIT 1 OFFSET $2
) THEN ARRAY(SELECT sq.seqrelid` + orderedSequences + `) END`

const sequenceFields = `SELECT sq.seqrelid, sq.seqmin, sq.seqmax, sq.seqincrement, sq.seqcycle,
  sc.relfilenode,
  n.nspname::text AS schema_name, sc.relname::text AS seq_name,
  pg_catalog.has_sequence_privilege(sq.seqrelid, 'SELECT,USAGE') AS readable`

// Restrict both dependency probes to this page before resolving the narrowest
// column. Keep the raw owner even for unreadable and never-used sequences.
const sequenceBindings = `
), counter_input AS (
  SELECT seqrelid FROM page
)` + catalogfacts.CounterColumnsFromInput + `SELECT p.schema_name, p.seq_name, `

const sequenceValue = `CASE WHEN p.readable
  THEN pg_catalog.pg_sequence_last_value(p.seqrelid::regclass) END`

const sequenceLimits = `,
  p.seqmin, p.seqmax, p.seqincrement, p.seqcycle AND NOT COALESCE(col.keyed,false),
  p.readable, COALESCE(col.label, ''), COALESCE(pg_catalog.format_type(col.atttypid,NULL),'')`

const sequenceOwners = `
FROM page p LEFT JOIN narrow_counter col ON col.seqid=p.seqrelid
ORDER BY 1, 2, p.seqrelid`

const sequencesSQL = tag + `WITH RECURSIVE page AS MATERIALIZED (
` + sequenceFields + orderedSequences + sequenceBindings + sequenceValue +
	sequenceLimits + sequenceOwners

// Each catalog row is unique by OID. Let PostgreSQL join all selected IDs
// together instead of repeating the schema and sequence scan for every ID.
const sequenceLookup = `
  JOIN (` + sequenceFields + sequenceFrom + `) p ON p.seqrelid = ids.id`

// Resolve every binding in the original snapshot before taking sequence locks.
const sequencePageSQL = tag + `WITH RECURSIVE page AS MATERIALIZED (
  SELECT p.* FROM pg_catalog.unnest($1::oid[]) AS ids(id)` + sequenceLookup +
	sequenceBindings + `NULL::bigint` + sequenceLimits + `, p.seqcycle, p.relfilenode` +
	sequenceOwners

// Only last values cross transactions. A missing row or a change of identity
// or readability invalidates the page. Compare names exactly across collations.
const sequenceLastSQL = tag + `SELECT p.seqrelid, ` + sequenceValue + `
  FROM ROWS FROM (pg_catalog.unnest($1::oid[]), pg_catalog.unnest($2::text[]),
                  pg_catalog.unnest($3::text[]), pg_catalog.unnest($4::bool[]))
  WITH ORDINALITY AS ids(id, ns, name, readable, pos)` + sequenceLookup + `
 WHERE p.schema_name COLLATE pg_catalog."C" = ids.ns
   AND p.seq_name COLLATE pg_catalog."C" = ids.name AND p.readable = ids.readable
 ORDER BY ids.pos`

// A sequence can change before its value lock or after its page releases it.
// Compare all selected definitions in one final snapshot. This takes no new
// sequence locks and cannot make live nextval or setval readings atomic.
const sequenceVerifySQL = tag + `SELECT p.seqrelid, p.schema_name, p.seq_name, p.readable,
  p.seqmin, p.seqmax, p.seqincrement, p.seqcycle, p.relfilenode
  FROM pg_catalog.unnest($1::oid[]) WITH ORDINALITY AS ids(id, pos)` + sequenceLookup + `
 ORDER BY ids.pos`

var errSequenceChanged = errors.New("a sequence changed during first look")

type sequenceRead struct {
	Sequence
	readable bool
	rawCycle bool // Cycle in the report also accounts for unique keys.
	fileNode uint32
}

func readSequencePages(ctx context.Context, tx pgx.Tx,
	next func() (pgx.Tx, error)) ([]Sequence, error) {
	var ids []uint32
	row := tx.QueryRow(ctx, sequenceIDsSQL, maxSequenceRows, sequencePageSize)
	if err := row.Scan(&ids); err != nil {
		return nil, fmt.Errorf("list sequence IDs: %w", err)
	}
	frozen, err := readSequenceBindings(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	for start := 0; start < len(ids); start += sequencePageSize {
		if next != nil {
			tx, err = next()
			if err != nil {
				return nil, err
			}
		}
		end := min(start+sequencePageSize, len(ids))
		if err := readSequenceValues(ctx, tx, ids[start:end], frozen[start:end]); err != nil {
			return nil, err
		}
	}
	if len(ids) > 0 {
		if err := verifySequenceSet(ctx, tx, ids, frozen); err != nil {
			return nil, err
		}
	}
	var out []Sequence
	for _, s := range frozen {
		if !s.readable || s.LastValue != nil {
			out = append(out, s.Sequence)
		}
	}
	return out, nil
}

func readSequenceBindings(ctx context.Context, tx pgx.Tx, ids []uint32) ([]sequenceRead, error) {
	if ids == nil {
		return readSequencePage(ctx, tx, nil)
	}
	out := make([]sequenceRead, 0, len(ids))
	for page := range slices.Chunk(ids, sequencePageSize) {
		got, err := readSequencePage(ctx, tx, page)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

func readSequencePage(ctx context.Context, tx pgx.Tx, ids []uint32) ([]sequenceRead, error) {
	var rows pgx.Rows
	var err error
	if ids == nil {
		rows, err = tx.Query(ctx, sequencesSQL, sequencePageSize)
	} else {
		rows, err = tx.Query(ctx, sequencePageSQL, ids)
	}
	if err != nil {
		return nil, fmt.Errorf("read sequences: %w", err)
	}
	defer rows.Close()
	var s sequenceRead
	fields := []any{&s.Schema, &s.Name, &s.LastValue, &s.Min, &s.Max, &s.Increment,
		&s.Cycle, &s.readable, &s.OwnerColumn, &s.OwnerType}
	if ids != nil {
		fields = append(fields, &s.rawCycle, &s.fileNode)
	}
	out := make([]sequenceRead, 0, len(ids))
	for rows.Next() {
		s = sequenceRead{}
		if err := rows.Scan(fields...); err != nil {
			return nil, fmt.Errorf("scan sequence: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read sequences: %w", err)
	}
	if ids != nil && len(out) != len(ids) {
		return nil, fmt.Errorf("read %d of %d selected sequences", len(out), len(ids))
	}
	return out, nil
}

func readSequenceValues(ctx context.Context, tx pgx.Tx, ids []uint32, page []sequenceRead) error {
	schemas := make([]string, len(page))
	names := make([]string, len(page))
	readable := make([]bool, len(page))
	for i, s := range page {
		schemas[i], names[i], readable[i] = s.Schema, s.Name, s.readable
	}
	rows, err := tx.Query(ctx, sequenceLastSQL, ids, schemas, names, readable)
	if err != nil {
		return fmt.Errorf("read sequence values: %w", err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var oid uint32
		var last *int64
		if err := rows.Scan(&oid, &last); err != nil {
			return fmt.Errorf("scan sequence value: %w", err)
		}
		if i >= len(ids) || oid != ids[i] {
			return errSequenceChanged
		}
		page[i].LastValue = last
		i++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read sequence values: %w", err)
	}
	if i != len(ids) {
		return errSequenceChanged
	}
	return nil
}

func verifySequenceSet(ctx context.Context, tx pgx.Tx, ids []uint32, frozen []sequenceRead) error {
	rows, err := tx.Query(ctx, sequenceVerifySQL, ids)
	if err != nil {
		return fmt.Errorf("verify sequence definitions: %w", err)
	}
	defer rows.Close()
	var got sequenceRead
	var oid uint32
	fields := []any{&oid, &got.Schema, &got.Name, &got.readable, &got.Min,
		&got.Max, &got.Increment, &got.rawCycle, &got.fileNode}
	i := 0
	for rows.Next() {
		if err := rows.Scan(fields...); err != nil {
			return fmt.Errorf("scan sequence definition: %w", err)
		}
		if i >= len(ids) || oid != ids[i] {
			return errSequenceChanged
		}
		want := frozen[i]
		if got.Schema != want.Schema || got.Name != want.Name || got.readable != want.readable ||
			got.fileNode == 0 || got.fileNode != want.fileNode || got.rawCycle != want.rawCycle ||
			got.Min != want.Min || got.Max != want.Max || got.Increment != want.Increment {
			return errSequenceChanged
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("verify sequence definitions: %w", err)
	}
	if i != len(ids) {
		return errSequenceChanged
	}
	return nil
}

const bloatSQL = tag + `SELECT s.schemaname::text, s.relname::text,
  c.relpages::bigint * current_setting('block_size')::bigint,
  s.n_live_tup, s.n_dead_tup, s.last_autovacuum
FROM pg_catalog.pg_stat_user_tables s
JOIN pg_catalog.pg_class c ON c.oid = s.relid
WHERE s.schemaname <> 'sage'
  AND c.relpages::bigint * current_setting('block_size')::bigint >= $1
  AND s.n_dead_tup > 0
ORDER BY s.n_dead_tup DESC
LIMIT $2`

func readTableStats(ctx context.Context, tx pgx.Tx, minBytes int64) ([]TableStat, error) {
	rows, err := tx.Query(ctx, bloatSQL, minBytes, maxBloatRows)
	if err != nil {
		return nil, fmt.Errorf("read table statistics: %w", err)
	}
	defer rows.Close()
	var out []TableStat
	for rows.Next() {
		var t TableStat
		if err := rows.Scan(&t.Schema, &t.Table, &t.SizeBytes, &t.Live, &t.Dead,
			&t.LastAutovacuum); err != nil {
			return nil, fmt.Errorf("scan table statistics: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read table statistics: %w", err)
	}
	return out, nil
}

const testSchemasSQL = tag + `SELECT n.nspname::text, count(c.oid)::int,
  COALESCE(sum(COALESCE(s.seq_scan, 0) + COALESCE(s.idx_scan, 0) + COALESCE(s.n_tup_ins, 0)
    + COALESCE(s.n_tup_upd, 0) + COALESCE(s.n_tup_del, 0)), 0)::bigint
FROM pg_catalog.pg_namespace n
LEFT JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relkind IN ('r', 'p')
LEFT JOIN pg_catalog.pg_stat_all_tables s ON s.relid = c.oid
WHERE ` + userSchemas + ` AND n.nspname ~* $1
GROUP BY n.nspname
ORDER BY n.nspname
LIMIT $2`

func readTestSchemas(ctx context.Context, tx pgx.Tx, pattern string) ([]Schema, error) {
	rows, err := tx.Query(ctx, testSchemasSQL, pattern, maxSchemaRows)
	if err != nil {
		return nil, fmt.Errorf("read test schemas: %w", err)
	}
	defer rows.Close()
	var out []Schema
	for rows.Next() {
		var s Schema
		if err := rows.Scan(&s.Name, &s.Tables, &s.Activity); err != nil {
			return nil, fmt.Errorf("scan test schema: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read test schemas: %w", err)
	}
	return out, nil
}

// extensionsSQL reads extension state without superuser: pg_settings hides
// settings the role may not read instead of failing.
const extensionsSQL = tag + `SELECT current_user::text,
  EXISTS (SELECT 1 FROM pg_catalog.pg_extension WHERE extname = 'pg_stat_statements'),
  EXISTS (SELECT 1 FROM pg_catalog.pg_extension WHERE extname = 'hypopg'),
  EXISTS (SELECT 1 FROM pg_catalog.pg_available_extensions WHERE name = 'hypopg'),
  EXISTS (SELECT 1 FROM pg_catalog.pg_settings WHERE name LIKE 'auto\_explain.%'),
  EXISTS (SELECT 1 FROM pg_catalog.pg_settings WHERE name = 'pg_stat_statements.max'),
  (SELECT setting FROM pg_catalog.pg_settings WHERE name = 'shared_preload_libraries'),
  (SELECT setting FROM pg_catalog.pg_settings WHERE name = 'session_preload_libraries'),
  ` + pgversion.QueryTextVisibleSQL

func readExtensions(ctx context.Context, tx pgx.Tx) (Extensions, error) {
	var e Extensions
	var gucs, readStats bool
	if err := tx.QueryRow(ctx, extensionsSQL).Scan(&e.Role, &e.StatStatementsInstalled,
		&e.HypoPGInstalled, &e.HypoPGAvailable, &e.AutoExplainLoaded, &gucs,
		&e.PreloadLibraries, &e.SessionPreloadLibraries, &readStats); err != nil {
		return e, fmt.Errorf("read extensions: %w", err)
	}
	loaded := gucs
	if e.PreloadLibraries != nil {
		loaded = loaded || preloads(*e.PreloadLibraries, "pg_stat_statements")
	}
	if e.PreloadLibraries != nil || gucs {
		e.StatStatementsLoaded = &loaded
	}
	if e.StatStatementsInstalled {
		e.QueryTextVisible = &readStats
	}
	return e, nil
}

func preloads(list, lib string) bool {
	for _, l := range strings.Split(list, ",") {
		if strings.TrimSpace(l) == lib {
			return true
		}
	}
	return false
}
