package earned

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Set-based evidence reads (roadmap 1.2). Each read is one statement for
// a list of pairs (or families): one pair for a promotion or an
// authorization, every pair of the grid for the Trust view (read by the
// Trust page and every approval card). The statement unnests the list and
// reads each pair through its index in a LATERAL subquery, so a database
// with a long history is never scanned whole, and a pair's read is the
// grid's read for that pair: the two cannot disagree.

// pairArrays splits pairs into the family and class arrays a statement
// unnests together.
func pairArrays(pairs []pairKey) ([]string, []string) {
	families := make([]string, 0, len(pairs))
	classes := make([]string, 0, len(pairs))
	for _, p := range pairs {
		families = append(families, string(p.family))
		classes = append(classes, string(p.class))
	}
	return families, classes
}

// familiesOf lists the distinct families of pairs, in order.
func familiesOf(pairs []pairKey) []string {
	seen := map[Family]bool{}
	var out []string
	for _, p := range pairs {
		if !seen[p.family] {
			seen[p.family] = true
			out = append(out, string(p.family))
		}
	}
	return out
}

// queryEach runs a statement and scans every row.
func (s *PostgresStore) queryEach(ctx context.Context, what, sql string, args []any,
	scan func(pgx.Rows) error) error {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return storeErr(what, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return storeErr(what, err)
		}
	}
	return storeErr(what, rows.Err())
}

const shadowSetSQL = `SELECT /* pg_sage */ f.family, s.reviewed, s.accepted, s.first
	FROM unnest($3::text[]) AS f(family)
	CROSS JOIN LATERAL (
		SELECT count(*) FILTER (WHERE r.reviewed_at >= $4) AS reviewed,
		       count(*) FILTER (WHERE r.reviewed_at >= $4 AND r.verdict = 'accepted')
		           AS accepted,
		       min(r.reviewed_at) AS first
		  FROM sage.sre_packet_reviews r
		 WHERE r.deployment_id = $1 AND r.database_name = $2 AND r.family = f.family
		   AND r.counts_as_evidence) s`

// shadowSet counts each family's packet reviews by a person since since,
// and the first such review ever. Reviews recorded through MCP are kept
// but are not evidence.
func (s *PostgresStore) shadowSet(ctx context.Context, families []string,
	since time.Time) (map[Family]Shadow, error) {
	out := map[Family]Shadow{}
	return out, s.readShadow(ctx, s, families, since, out)
}

func (s *PostgresStore) readShadow(ctx context.Context, r reads, families []string,
	since time.Time, out map[Family]Shadow) error {
	return r.each(ctx, "read shadow record", shadowSetSQL,
		[]any{s.deployment, s.database, families, since}, func(rows pgx.Rows) error {
			var f string
			var sh Shadow
			var first *time.Time
			if err := rows.Scan(&f, &sh.Reviewed, &sh.Accepted, &first); err != nil {
				return err
			}
			if first != nil {
				sh.FirstReviewAt = first.UTC()
			}
			out[Family(f)] = sh
			return nil
		})
}

const reviewMarksSQL = `SELECT /* pg_sage */ f.family, m.reviewed_at, m.accepted
	FROM unnest($3::text[]) AS f(family)
	CROSS JOIN LATERAL (
		SELECT r.reviewed_at, r.verdict = 'accepted' AS accepted
		  FROM sage.sre_packet_reviews r
		 WHERE r.deployment_id = $1 AND r.database_name = $2 AND r.family = f.family
		   AND r.counts_as_evidence AND r.reviewed_at >= $4
		 ORDER BY r.reviewed_at
		 LIMIT $5) m`

// readReviewMarks reads each family's shadow reviews since since, oldest
// first and at most maxReviewMarks of them: the reviews whose leaving
// the window expires it (earned-06).
func (s *PostgresStore) readReviewMarks(ctx context.Context, r reads, families []string,
	since time.Time, out map[Family][]reviewMark) error {
	return r.each(ctx, "read shadow reviews", reviewMarksSQL,
		[]any{s.deployment, s.database, families, since, maxReviewMarks},
		func(rows pgx.Rows) error {
			var f string
			var m reviewMark
			if err := rows.Scan(&f, &m.at, &m.accepted); err != nil {
				return err
			}
			m.at = m.at.UTC()
			out[Family(f)] = append(out[Family(f)], m)
			return nil
		})
}

// ShadowStats is one family's shadow record on the database.
func (s *PostgresStore) ShadowStats(ctx context.Context, f Family, since time.Time) (Shadow,
	error) {
	set, err := s.shadowSet(ctx, []string{string(f)}, since)
	return set[f], err
}

// liveSetSQL counts each pair's live record. A verified recovery an
// operator later rolled back (a rollback row for its action) is no
// credit: it counts as unverified, as it does when the rollback landed
// before the reconciler first read the action (earned-01).
// Only outcomes contributing to a count enter the aggregate. Even a non-L2
// verified recovery with an action can be rolled back and count as unverified.
const liveSetSQL = `SELECT /* pg_sage */ p.family, p.action_class, l.verified, l.harmful,
	l.unverified
	FROM unnest($3::text[], $4::text[]) AS p(family, action_class)
	CROSS JOIN LATERAL (
		SELECT count(*) FILTER (WHERE o.result = 'verified_recovery' AND o.level = 2
		                          AND NOT x.rolled_back) AS verified,
		       count(*) FILTER (WHERE o.result IN ('harmful', 'safety_violation'))
		           AS harmful,
		       count(*) FILTER (WHERE o.result = 'unverified'
		                           OR x.rolled_back)
		           AS unverified
		  FROM sage.sre_autonomy_outcomes o
		  CROSS JOIN LATERAL (SELECT o.result = 'verified_recovery'
		        AND o.action_log_id IS NOT NULL AND EXISTS (
		        SELECT 1 FROM sage.sre_autonomy_outcomes b
		         WHERE b.deployment_id = o.deployment_id
		           AND b.database_name = o.database_name
		           AND b.action_log_id = o.action_log_id AND b.source = 'rollback')
		        AS rolled_back) x
		 WHERE o.deployment_id = $1 AND o.database_name = $2 AND o.family = p.family
		   AND o.action_class = p.action_class
		   AND (o.result IN ('harmful', 'safety_violation', 'unverified')
		        OR (o.result = 'verified_recovery'
		            AND (o.level = 2 OR o.action_log_id IS NOT NULL)))) l`

// liveSet counts each pair's verified L2 recoveries (none an operator
// rolled back), harmful and unverified outcomes.
func (s *PostgresStore) liveSet(ctx context.Context, pairs []pairKey) (map[pairKey]Live,
	error) {
	out := map[pairKey]Live{}
	return out, s.readLive(ctx, s, pairs, out)
}

func (s *PostgresStore) readLive(ctx context.Context, r reads, pairs []pairKey,
	out map[pairKey]Live) error {
	families, classes := pairArrays(pairs)
	return r.each(ctx, "read live record", liveSetSQL,
		[]any{s.deployment, s.database, families, classes}, func(rows pgx.Rows) error {
			var f, c string
			var l Live
			if err := rows.Scan(&f, &c, &l.VerifiedL2, &l.HarmfulPair,
				&l.Unverified); err != nil {
				return err
			}
			out[pairKey{Family(f), ActionClass(c)}] = l
			return nil
		})
}

// LiveStats is one pair's live record on the database.
func (s *PostgresStore) LiveStats(ctx context.Context, f Family, c ActionClass) (Live,
	error) {
	set, err := s.liveSet(ctx, []pairKey{{f, c}})
	return set[pairKey{f, c}], err
}

// familySafetyRow is a family's harmful or unsafe outcomes in a window
// and the newest one's time.
type familySafetyRow struct {
	n    int
	last time.Time
}

const safetySetSQL = `SELECT /* pg_sage */ f.family, s.n, s.last
	FROM unnest($4::text[]) AS f(family)
	CROSS JOIN LATERAL (
		SELECT count(*) AS n, max(o.recorded_at) AS last
		  FROM sage.sre_autonomy_outcomes o
		 WHERE o.deployment_id = $1 AND o.database_name = $2 AND o.family = f.family
		   AND o.recorded_at >= $3 AND o.result IN ('harmful', 'safety_violation')) s`

// safetySet counts each family's harmful or unsafe outcomes since since.
func (s *PostgresStore) safetySet(ctx context.Context, families []string,
	since time.Time) (map[Family]familySafetyRow, error) {
	out := map[Family]familySafetyRow{}
	return out, s.readSafety(ctx, s, families, since, out)
}

func (s *PostgresStore) readSafety(ctx context.Context, r reads, families []string,
	since time.Time, out map[Family]familySafetyRow) error {
	return r.each(ctx, "read family safety record", safetySetSQL,
		[]any{s.deployment, s.database, since, families}, func(rows pgx.Rows) error {
			var f string
			var row familySafetyRow
			var last *time.Time
			if err := rows.Scan(&f, &row.n, &last); err != nil {
				return err
			}
			if last != nil {
				row.last = last.UTC()
			}
			out[Family(f)] = row
			return nil
		})
}

// FamilyViolations counts the database's harmful or unsafe outcomes of a
// family since since.
func (s *PostgresStore) FamilyViolations(ctx context.Context, f Family,
	since time.Time) (int, error) {
	set, err := s.safetySet(ctx, []string{string(f)}, since)
	return set[f].n, err
}
