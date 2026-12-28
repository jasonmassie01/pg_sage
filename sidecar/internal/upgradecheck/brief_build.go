package upgradecheck

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// briefFacts are what the brief reads beyond the checks, in the run's
// read-only transaction: each read under its own savepoint, so one that
// fails leaves only its section unknown.
type briefFacts struct {
	installed      []extension
	installedErr   error
	installedTotal int
	comparison     string
	active         map[string]string
	// available is the target member's versions per extension; nil is
	// unknown, with availableWhy.
	available    map[string][]string
	availableWhy string
	reindex      []ReindexStep
	reindexTotal int
	reindexErr   error
	// shares are the tables' query-time shares (drill-02c), sharesErr why
	// they could not be read.
	shares      []TableShare
	sharesTotal int
	sharesErr   error
}

// An ordinary text or varchar key has no expression, predicate or stored computation
// to compare across a text boundary. Recheck its column and collation at cutover.
// Keep every other shape in the inventory even when its proof is unavailable.
const plainTextKeySQL = `COALESCE(pg_catalog.min(
    pg_catalog.format('%I COLLATE %I.%I%s%s%s', a.attname, cn.nspname, co.collname,
      CASE WHEN a.atttypid = 'pg_catalog.varchar'::regtype THEN
        ' ' || pg_catalog.format_type(a.atttypid, a.atttypmod) END,
      CASE WHEN i.indisunique THEN ' UNIQUE' END,
      CASE WHEN i.indoption[0] <> 0 THEN ' flags=' || i.indoption[0] END)
  ) FILTER (WHERE i.indnatts = 1 AND i.indnkeyatts = 1
    AND i.indisvalid AND i.indisready AND i.indislive AND NOT i.indisexclusion
    AND i.indexprs IS NULL AND i.indpred IS NULL AND a.attgenerated = ''
    AND a.attnum > 0 AND NOT a.attisdropped
    AND a.atttypid IN ('pg_catalog.text'::regtype, 'pg_catalog.varchar'::regtype)
    AND a.attcollation = co.oid AND am.amname = 'btree' AND oc.opcmethod = am.oid
    AND oc.opcdefault AND oc.opcname = 'text_ops' AND oc.opcnamespace = 'pg_catalog'::regnamespace
    AND tc.relkind = 'r' AND ic.relkind = 'i' AND NOT tc.relispartition
    AND tc.relpersistence = 'p' AND n.nspname !~ '^pg_temp_'), '')`

// reindexSQL: indexes with a key whose collation's recorded version
// differs from the library's (the U5 collation rows), as table and index.
// $1 is the row limit.
const reindexSQLHead = Tag + `SELECT pg_catalog.format('%I.%I', n.nspname, ic.relname),
  pg_catalog.format('%I.%I', tn.nspname, tc.relname),
  pg_catalog.string_agg(DISTINCT co.collname::text, ',' ORDER BY co.collname::text),
  ` + plainTextKeySQL + `, count(*) OVER ()
FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid
JOIN pg_catalog.pg_namespace n ON n.oid = ic.relnamespace
JOIN pg_catalog.pg_class tc ON tc.oid = i.indrelid
JOIN pg_catalog.pg_namespace tn ON tn.oid = tc.relnamespace
JOIN pg_catalog.unnest(i.indcollation::oid[]) AS k(coll) ON true
JOIN pg_catalog.pg_collation co ON co.oid = k.coll
JOIN pg_catalog.pg_namespace cn ON cn.oid = co.collnamespace
LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = tc.oid AND a.attnum = i.indkey[0]
LEFT JOIN pg_catalog.pg_opclass oc ON oc.oid = i.indclass[0]
LEFT JOIN pg_catalog.pg_am am ON am.oid = ic.relam
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_toast'
  AND ((co.collversion IS NOT NULL
        AND co.collversion IS DISTINCT FROM pg_catalog.pg_collation_actual_version(co.oid))`

// reindexDefaultArm (PostgreSQL 15+): keys on the database's default
// collation when the database's recorded collation version changed.
const reindexDefaultArm = `
    OR (co.oid = 100 AND EXISTS (SELECT 1 FROM pg_catalog.pg_database d
      WHERE d.datname = current_database() AND d.datcollversion IS NOT NULL
        AND d.datcollversion IS DISTINCT FROM
            pg_catalog.pg_database_collation_actual_version(d.oid)))`

const reindexSQLTail = `)
GROUP BY n.nspname, ic.relname, tn.nspname, tc.relname
ORDER BY 1
LIMIT $1`

func reindexSQL(major int) string {
	if major >= 15 {
		return reindexSQLHead + reindexDefaultArm + reindexSQLTail
	}
	return reindexSQLHead + reindexSQLTail
}

// BuildBrief runs the readiness checks for t (Major 0 is
// DefaultTargetMajor) and builds the brief from that one run, in its
// read-only transaction. It fails as Run does.
func BuildBrief(ctx context.Context, pool *pgxpool.Pool, t Target, opts BriefOptions) (Brief,
	error) {
	if pool == nil {
		return Brief{}, ErrNoPool
	}
	if t.Major == 0 {
		t.Major = DefaultTargetMajor(opts.NewestOfferedMajor)
	}
	if err := t.ValidateStatic(); err != nil {
		return Brief{}, err
	}
	if limit := opts.NewestOfferedMajor; limit > 0 && t.Major > limit {
		return Brief{}, fmt.Errorf("%w: target_major %d exceeds the provider's newest "+
			"offered major %d", ErrInvalidTarget, t.Major, limit)
	}
	var facts briefFacts
	run := opts.Options
	run.brief = &facts
	rep, err := Run(ctx, pool, t, run)
	if err != nil {
		return Brief{}, err
	}
	if ctx.Err() != nil { // a section read cut short is not an unknown
		return Brief{}, fmt.Errorf("upgrade brief: %w", ctx.Err())
	}
	return newBrief(rep, facts, opts), nil
}

func readBriefFacts(ctx context.Context, tx pgx.Tx, in input) briefFacts {
	var f briefFacts
	if in.opts.brief != nil {
		f = *in.opts.brief
	} else {
		// Standalone catalog inspection without a preceding readiness run.
		f.installedErr = catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
			return f.compareOnTarget(ctx, sp, in)
		})
	}
	f.reindexErr = catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		rows, total, err := collect(ctx, sp, []string{
			"index", "table", "collations", "plain_key"},
			reindexSQL(in.src.major))
		if err != nil {
			return err
		}
		f.reindexTotal = total
		for _, r := range rows {
			action := verifyTextIndex
			collations := strings.Split(r["collations"], ",")
			if r["plain_key"] != "" {
				action = ReindexAction
				collations = []string{r["collations"]} // one identifier, possibly containing commas
			}
			f.reindex = append(f.reindex, ReindexStep{Action: action,
				Index: r["index"], Table: r["table"], PlainTextKey: r["plain_key"],
				Collations: collations,
				Reason: "the collation's recorded version differs from the library's: " +
					"keys may sort differently"})
		}
		return nil
	})
	f.shares, f.sharesTotal, f.sharesErr = readTableShares(ctx, tx)
	return f
}

// targetVersions reads what the target member offers for U2 and the brief. Nil
// with the reason when there is no member or it is not at the target.
func targetVersions(ctx context.Context, in input, installed []extension) (
	map[string][]string, string) {
	if in.opts.TargetDB == nil {
		if in.opts.TargetDatabase != "" {
			return nil, "Could not verify the major of target_database " + in.opts.TargetDatabase + "."
		}
		return nil, "no target_database was named: name a fleet member already at " +
			"PostgreSQL " + strconv.Itoa(in.target.Major) + "; pg_sage does not guess " +
			"what the target ships"
	}
	active := map[string]string{}
	available, major, err := readAvailable(ctx, in.opts.TargetDB, in.opts.timeout(),
		installed, active)
	if err != nil {
		return nil, "the target database could not be read: " + err.Error()
	}
	if major != in.target.Major {
		return nil, fmt.Sprintf("target_database %s runs PostgreSQL %d, not the target %d",
			in.opts.TargetDatabase, major, in.target.Major)
	}
	if in.opts.brief != nil && (in.target.Method == Logical || in.target.Method == BlueGreen) {
		in.opts.brief.active = active
	}
	return available, ""
}

// A monitored member is comparison evidence. A matching major and provider
// still cannot establish what the planned deployment will actually ship.
func memberScope(in input) string {
	scope := "Comparison only. Verify extension availability on the actual deployment."
	switch {
	case in.opts.TargetProvider == "":
		return scope + " The comparison provider is unverified."
	case in.target.Provider != "" && in.opts.TargetProvider != in.target.Provider:
		return scope + " The source reports " + in.target.Provider +
			" and the comparison member reports " + in.opts.TargetProvider + "."
	default:
		return scope + " The comparison member reports " + in.opts.TargetProvider + "."
	}
}

func (f *briefFacts) inventoryLimit() string {
	return fmt.Sprintf("Only %d of %d source extensions were inspected. "+
		"Verify the remaining extensions.", len(f.installed), f.installedTotal)
}
