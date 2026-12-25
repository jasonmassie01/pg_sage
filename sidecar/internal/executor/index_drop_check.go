package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
)

// The last look at the catalog before an index is dropped (CHG-04). A
// proposal is a snapshot: by the time someone says yes, the copy that was
// to stay may be gone, unusable or another index, or the index itself may
// have become part of a constraint. DROP INDEX CONCURRENTLY names its
// target and runs outside a transaction, so indexDrop repeats this check in
// the session that drops, and looks at the kept copy once more afterwards.

// ErrIndexDropRefused refuses an index drop that the catalog no longer
// supports (HTTP 409). Nothing ran.
var ErrIndexDropRefused = errors.New("the index drop is not safe any more")

// IndexDropRefusal is why an index is not dropped, as one sentence for the
// person who asked for it.
type IndexDropRefusal struct {
	Sentence string
	// Late: the change was already approved and starting.
	Late bool
	// missing: the index to drop does not exist.
	missing   bool
	privilege bool
}

func (r *IndexDropRefusal) Error() string { return r.Sentence }

func (r *IndexDropRefusal) Is(target error) bool { return target == ErrIndexDropRefused }

// Code is the refusal's stable name for the API.
func (r *IndexDropRefusal) Code() string {
	if r.privilege {
		return "missing_privilege"
	}
	if r.Late {
		return "changed_meanwhile"
	}
	return "content_changed"
}

func refuseDrop(format string, args ...any) error {
	return &IndexDropRefusal{Sentence: fmt.Sprintf(format, args...)}
}

// indexFacts is one index as pg_index, pg_class and pg_constraint describe
// it. Keys hold column (or expression), operator class with its options,
// collation in key order. Order holds sort options. Included holds column numbers.
type indexFacts struct {
	OID             uint32   `json:"oid"`
	CanRestore      bool     `json:"can_restore"`
	Schema          string   `json:"schema"`
	Name            string   `json:"name"`
	Table           uint32   `json:"table"`
	Method          uint32   `json:"method"`
	AM              string   `json:"am"`
	Order           []int16  `json:"directions"`
	Clustered       bool     `json:"clustered"`
	Unique          bool     `json:"uniq"`
	Primary         bool     `json:"prim"`
	Exclusion       bool     `json:"excl"`
	ReplicaIdentity bool     `json:"replident"`
	Valid           bool     `json:"valid"`
	Ready           bool     `json:"ready"`
	Live            bool     `json:"live"`
	Immediate       bool     `json:"immediate"`
	NullsEqual      bool     `json:"nulls_equal"`
	Attached        bool     `json:"attached"`
	Building        bool     `json:"building"`
	Changing        bool     `json:"changing"`
	Constraint      string   `json:"con"`
	ConstraintTable string   `json:"con_table"`
	ConstraintIsFK  bool     `json:"con_fk"`
	Keys            []string `json:"keys"`
	KeyColumns      []int    `json:"key_columns"`
	Included        []int    `json:"included"`
	Predicate       string   `json:"pred"`
}

func (x indexFacts) usable() bool { return x.Valid && x.Ready && x.Live }

func (x indexFacts) qualified() string { return x.Schema + "." + x.Name }

// quoted is the index's name as the sentences print it.
func (x indexFacts) quoted() string { return "`" + x.Name + "`" }

// dropTableFactsSQL reads every index of the table that index $1 is on.
// changing: another session holds or waits for a lock that a drop, a
// rebuild or an ALTER of that index takes. A role that may not see another
// role's build gets no table in the progress view; that counts as building.
const dropTableFactsSQL = `/* pg_sage executor */ SELECT COALESCE(jsonb_agg(jsonb_build_object(
  'can_restore', pg_catalog.has_schema_privilege(n.oid,'CREATE'),
  'oid', i.indexrelid::bigint, 'schema', n.nspname, 'name', c.relname,
  'table', i.indrelid::bigint, 'method', c.relam::bigint, 'uniq', i.indisunique,
  'directions', i.indoption::int2[], 'clustered', i.indisclustered,
  'am', (SELECT amname FROM pg_catalog.pg_am WHERE oid=c.relam),
  'prim', i.indisprimary, 'excl', i.indisexclusion, 'replident', i.indisreplident,
  'valid', i.indisvalid, 'ready', i.indisready, 'live', i.indislive,
  'immediate', i.indimmediate,
  'nulls_equal', COALESCE((to_jsonb(i) ->> 'indnullsnotdistinct')::boolean, false),
  'attached', EXISTS (SELECT FROM pg_catalog.pg_inherits h WHERE h.inhrelid = i.indexrelid),
  'building', EXISTS (SELECT FROM pg_catalog.pg_stat_progress_create_index p
     WHERE p.datname = current_database() AND (p.relid = i.indrelid OR p.relid IS NULL)),
  'changing', EXISTS (SELECT FROM pg_catalog.pg_locks l
     WHERE l.locktype = 'relation' AND l.relation = i.indexrelid
       AND l.database = (SELECT oid FROM pg_catalog.pg_database
                          WHERE datname = current_database())
       AND l.pid IS DISTINCT FROM pg_backend_pid()
       AND l.mode IN ('ShareUpdateExclusiveLock', 'AccessExclusiveLock')),
  'con', COALESCE(k.conname, ''), 'con_table', COALESCE(k.relname, ''),
  'con_fk', COALESCE(k.contype = 'f', false),
  'keys', (SELECT jsonb_agg(jsonb_build_array(
       CASE WHEN i.indkey[s.n - 1] = 0
            THEN pg_catalog.pg_get_indexdef(i.indexrelid, s.n, false)
            ELSE i.indkey[s.n - 1]::text END,
       i.indclass[s.n - 1]::bigint, i.indcollation[s.n - 1]::bigint,
       COALESCE(a.attoptions::text, ''))::text ORDER BY s.n)
     FROM generate_series(1, i.indnkeyatts) s(n)
     LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indexrelid AND a.attnum = s.n),
  'key_columns', (SELECT jsonb_agg(i.indkey[s.n - 1] ORDER BY s.n)
     FROM generate_series(1, i.indnkeyatts) s(n)),
  'included', (SELECT COALESCE(jsonb_agg(i.indkey[s.n - 1] ORDER BY s.n), '[]'::jsonb)
     FROM generate_series(i.indnkeyatts + 1, i.indnatts) s(n)),
  'pred', COALESCE(pg_catalog.pg_get_expr(i.indpred, i.indrelid), '')) ORDER BY i.indexrelid),
  '[]'::jsonb)::text
 FROM pg_catalog.pg_index i
 JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
 JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN LATERAL (SELECT q.conname, q.contype, t.relname FROM pg_catalog.pg_constraint q
   LEFT JOIN pg_catalog.pg_class t ON t.oid = q.conrelid
   WHERE q.conindid = i.indexrelid ORDER BY q.contype = 'f', q.oid LIMIT 1) k ON true
 WHERE i.indrelid = (SELECT v.indrelid FROM pg_catalog.pg_index v
                      WHERE v.indexrelid = $1::bigint::oid)`

func readDropTableFacts(ctx context.Context, q rowQuerier, oid uint32) ([]indexFacts, error) {
	var raw string
	if err := q.QueryRow(ctx, dropTableFactsSQL, int64(oid)).Scan(&raw); err != nil {
		return nil, fmt.Errorf("read the indexes beside the one to drop: %w", err)
	}
	var facts []indexFacts
	if err := json.Unmarshal([]byte(raw), &facts); err != nil {
		return nil, fmt.Errorf("decode the indexes beside the one to drop: %w", err)
	}
	return facts, nil
}

func factsOf(facts []indexFacts, oid uint32) (indexFacts, bool) {
	i := slices.IndexFunc(facts, func(x indexFacts) bool { return oid != 0 && x.OID == oid })
	if i < 0 {
		return indexFacts{}, false
	}
	return facts[i], true
}

// CheckIndexDrop reads the catalog on q and refuses (ErrIndexDropRefused)
// to drop index dropOID when it cannot be spared: it enforces a rule, is
// attached to a partitioned index, or keepOID, the copy that is to stay (0:
// none), does not do all of its work. Without such a copy, no foreign key
// may lose its only usable index.
func CheckIndexDrop(ctx context.Context, q rowQuerier, dropOID, keepOID uint32) error {
	facts, err := readDropTableFacts(ctx, q, dropOID)
	if err != nil {
		return err
	}
	drop, ok := factsOf(facts, dropOID)
	if !ok {
		return refuseDrop("The index to remove no longer exists.")
	}
	if keepOID == 0 {
		if err := checkDroppable(drop, indexFacts{}); err != nil {
			return err
		}
		return checkForeignKeySupport(ctx, q, drop)
	}
	keep, ok := factsOf(facts, keepOID)
	if !ok {
		return keptGone("The other copy")
	}
	return checkCopy(drop, keep)
}

// keptGone refuses because the copy to keep does not exist any more.
func keptGone(name string) error {
	return refuseDrop("%s was the copy to keep, and it is gone.", name)
}

// checkCopy refuses unless keep makes drop superfluous.
func checkCopy(drop, keep indexFacts) error {
	switch {
	case !keep.usable():
		return refuseDrop("%s was the copy to keep, and it cannot be used now.", keep.quoted())
	case keep.Changing:
		return refuseDrop("%s is the copy to keep, and another change is working on it.",
			keep.quoted())
	case !covers(keep, drop):
		return refuseDrop("%s does not do all the work of %s, so %s stays.", keep.quoted(),
			drop.quoted(), drop.quoted())
	}
	return checkDroppable(drop, keep)
}

// checkDroppable refuses an index that enforces a rule or that PostgreSQL
// needs. An index that is unusable enforces nothing, so it may be unique; a
// unique one also goes when keep is an exact copy.
func checkDroppable(x, keep indexFacts) error {
	switch {
	case !x.CanRestore:
		return &IndexDropRefusal{privilege: true, Sentence: fmt.Sprintf(
			"pg_sage may remove this index but could not build it back. "+
				"It needs CREATE on schema `%s`.", x.Schema)}
	case x.Changing:
		return refuseDrop("Another change is working on %s. It stays.", x.quoted())
	case x.Primary:
		return refuseDrop("%s is the primary key of its table, so it stays.", x.quoted())
	case x.Exclusion:
		return refuseDrop("%s enforces an exclusion rule, so it stays.", x.quoted())
	case x.ReplicaIdentity:
		return refuseDrop("%s is the replica identity of its table: replication needs it "+
			"to find the rows that change.", x.quoted())
	case x.Clustered:
		return refuseDrop("%s is the table's clustering index and must stay.", x.quoted())
	case x.ConstraintIsFK:
		return refuseDrop("%s is what the foreign key `%s` of table `%s` points at, so it stays.",
			x.quoted(), x.Constraint, x.ConstraintTable)
	case x.Constraint != "":
		return refuseDrop("%s belongs to the constraint `%s`, so it stays.", x.quoted(),
			x.Constraint)
	case x.Attached:
		return refuseDrop("%s is part of an index on the whole partitioned table and cannot "+
			"be removed alone.", x.quoted())
	case !x.Valid && x.Building:
		return refuseDrop("An index build is running on this table, so %s may be in the "+
			"middle of it.", x.quoted())
	case x.Valid && x.Unique && !sameUniqueRule(x, keep):
		return refuseDrop("%s keeps duplicate rows out, and no other index does the same.",
			x.quoted())
	}
	return nil
}

// sameUniqueRule reports that keep enforces exactly x's uniqueness.
func sameUniqueRule(x, keep indexFacts) bool {
	return keep.OID != 0 && keep.OID != x.OID && keep.Unique && keep.usable() &&
		keep.Method == x.Method && keep.Table == x.Table && keep.Immediate == x.Immediate &&
		keep.NullsEqual == x.NullsEqual && keep.Predicate == x.Predicate &&
		slices.Equal(keep.Keys, x.Keys) && sameDropOrder(keep, x) &&
		slices.Equal(keep.Included, x.Included)
}

// Compare the entire prefix in one direction. Matching the directions
// separately per column would admit an unusable mixed sort.
func sameDropOrder(keep, drop indexFacts) bool {
	if keep.AM == "" || drop.AM == "" {
		return false
	}
	n := len(drop.Keys)
	return keep.AM == drop.AM && len(keep.Order) >= n && len(drop.Order) == n &&
		catalogfacts.SameOrder(keep.AM, keep.Order[:n], drop.Order)
}

// covers reports that keep serves every lookup of drop: same table and
// method, drop's keys lead keep's, drop's included columns are in keep, and
// keep has no condition that drop does not have too.
func covers(keep, drop indexFacts) bool {
	if keep.OID == drop.OID || keep.Table != drop.Table || keep.Method != drop.Method ||
		len(drop.Keys) == 0 || len(keep.Keys) < len(drop.Keys) ||
		!slices.Equal(keep.Keys[:len(drop.Keys)], drop.Keys) || !sameDropOrder(keep, drop) ||
		(keep.Predicate != "" && keep.Predicate != drop.Predicate &&
			!catalogfacts.PredicateCovers(keep.Predicate, drop.Predicate)) {
		return false
	}
	for _, column := range drop.Included {
		if !slices.Contains(keep.Included, column) && !slices.Contains(keep.KeyColumns, column) {
			return false
		}
	}
	return true
}

// foreignKeyLossSQL names a foreign key of index $1's table that only this
// index supports: its columns lead a usable b-tree (or are all of a hash
// index) without a condition.
const foreignKeyLossSQL = `/* pg_sage executor */ WITH ix AS (
  SELECT i.indexrelid, i.indrelid, (i.indkey::int2[])[0:i.indnkeyatts - 1] AS keys, m.amname
    FROM pg_catalog.pg_index v
    JOIN pg_catalog.pg_index i ON i.indrelid = v.indrelid
    JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
    JOIN pg_catalog.pg_am m ON m.oid = c.relam
   WHERE v.indexrelid = $1::bigint::oid AND i.indpred IS NULL
     AND i.indisvalid AND i.indisready AND i.indislive AND m.amname IN ('btree', 'hash')),
 supports AS (
  SELECT k.oid, k.conname, ix.indexrelid
    FROM pg_catalog.pg_constraint k
    JOIN ix ON ix.indrelid = k.conrelid
   WHERE k.contype = 'f' AND cardinality(ix.keys) >= cardinality(k.conkey)
     AND (ix.amname = 'btree' OR cardinality(ix.keys) = 1)
     AND ix.keys[1:cardinality(k.conkey)] @> k.conkey
     AND ix.keys[1:cardinality(k.conkey)] <@ k.conkey)
 SELECT COALESCE((SELECT s.conname::text FROM supports s
   WHERE s.indexrelid = $1::bigint::oid AND NOT EXISTS (SELECT FROM supports o
     WHERE o.oid = s.oid AND o.indexrelid <> s.indexrelid) ORDER BY s.conname LIMIT 1), '')`

func checkForeignKeySupport(ctx context.Context, q rowQuerier, drop indexFacts) error {
	if !drop.usable() {
		return nil // it supports nothing now
	}
	var name string
	if err := q.QueryRow(ctx, foreignKeyLossSQL, int64(drop.OID)).Scan(&name); err != nil {
		return fmt.Errorf("read the foreign keys that %s supports: %w", drop.Name, err)
	}
	if name != "" {
		return refuseDrop("%s is the only index that supports the foreign key `%s`, so it stays.",
			drop.quoted(), name)
	}
	return nil
}

// Evidence missing from older proposals may be looked up by name. Corrupt
// evidence must never silently switch to name-only matching or wrap an OID.
func evidenceOID(detail map[string]any, key string) (uint32, error) {
	value, present := detail[key]
	if !present {
		return 0, nil
	}
	n := detailInt64(value)
	fraction, isFloat := value.(float64)
	if n <= 0 || n > math.MaxUint32 || (isFloat && fraction != float64(n)) {
		return 0, refuseDrop("The index copy has invalid identity evidence. Review it again.")
	}
	return uint32(n), nil
}

func keptIndexName(detail map[string]any) (string, uint32, error) {
	oid, err := evidenceOID(detail, "keep_index_oid")
	if err != nil {
		return "", 0, err
	}
	for _, key := range []string{"keep_index", "superset", "covered_by"} {
		if v, present := detail[key]; present {
			name, ok := v.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return "", 0, refuseDrop("The name of the copy to keep is invalid.")
			}
			return name, oid, nil
		}
	}
	if oid != 0 {
		return "", 0, refuseDrop("The name of the copy to keep is missing.")
	}
	return "", 0, nil
}

// claimsCopy reports a finding category whose reason to drop an index is
// that another index does its work.
func claimsCopy(category string) bool {
	return category == "duplicate_index" || category == "tuning_index_drop" ||
		category == "redundant_index" ||
		strings.HasSuffix(category, "overlapping_index")
}

// chooseKept resolves the copy that category's finding keeps. An older
// finding without an OID is resolved by name; one that only claims a copy
// gets the first index that does the work. The zero value: none is needed.
func chooseKept(facts []indexFacts, drop indexFacts, category string,
	detail map[string]any) (indexFacts, error) {
	target, err := evidenceOID(detail, "drop_index_oid")
	if err != nil {
		return indexFacts{}, err
	}
	if target != 0 && drop.OID != target {
		return indexFacts{}, refuseDrop("%s is another index now.", drop.quoted())
	}
	name, oid, err := keptIndexName(detail)
	if err != nil {
		return indexFacts{}, err
	}
	if name == "" {
		if !claimsCopy(category) {
			return indexFacts{}, nil
		}
		for _, x := range facts {
			if x.usable() && !x.Changing && covers(x, drop) &&
				(!drop.Unique || sameUniqueRule(drop, x)) {
				return x, nil
			}
		}
		return indexFacts{}, refuseDrop("No other index does the work of %s, so it stays.",
			drop.quoted())
	}
	for _, x := range facts {
		if name != x.qualified() && name != x.Name && name != qualifiedName(x.Schema, x.Name) {
			continue
		}
		if oid != 0 && x.OID != oid {
			return x, refuseDrop("%s was the copy to keep, and another index has its name now.",
				x.quoted())
		}
		return x, nil
	}
	parts := strings.Split(name, ".")
	return indexFacts{}, keptGone("`" + strings.Trim(parts[len(parts)-1], `"`) + "`")
}
