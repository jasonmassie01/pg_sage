package analyzer

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/findingcat"
)

// receiptClockSkew is how far the sidecar clock may run ahead of the
// database before an evidence time counts as from the future.
const receiptClockSkew = 30 * time.Second

// receiptRow is one category's review receipt.
type receiptRow struct {
	category, state string
	at              time.Time
	ttl             time.Duration
	missing         int32
}

// Record only explicit rule evaluations. A finding or a successful overall
// advisor run is insufficient. Retrying an older cycle cannot renew coverage.
func (a *Analyzer) recordReviewReceipts(ctx context.Context, cycleErr error) error {
	if a.pool == nil || a.currentConfig() == nil || a.eval == nil ||
		a.eval.collectedAt.IsZero() || a.databaseName == "" {
		return nil
	}
	// Persist a failed finalization even if the cycle exhausted its deadline.
	// Otherwise the previous successful receipt stays green until expiration.
	if cycleErr == nil {
		cycleErr = ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return a.writeReviewReceipts(ctx, a.reviewReceiptRows(cycleErr))
}

// reviewReceiptRows are this cycle's receipts: every category of a
// producer that reports through the cycle, every category the cycle
// marked, and every attested category. Other producers' categories get
// no receipt, so the grade does not blame them for the analyzer's silence.
func (a *Analyzer) reviewReceiptRows(cycleErr error) []receiptRow {
	ttl := 3 * a.currentConfig().Analyzer.Interval()
	attested := a.attestedCoverage(ttl)
	var rows []receiptRow
	for _, c := range findingcat.All() {
		if c.Prefix {
			continue
		}
		state := a.reviewRuleStatus(c, cycleErr)
		touched := a.eval.touched(c.Name)
		// A cycle that marked an attested category decides it unless it
		// succeeded: a failed write of the attestor's findings, or a rule
		// pack that disables it, must not pass on the attestation.
		r, ok := attested[c.Name]
		if ok && (!touched || state == CoverageSuccess) {
			rows = append(rows, r)
			continue
		}
		if !touched && !isReceiptProducer(c.Producer) {
			continue
		}
		// An overruled attestation may postdate the snapshot (the detector
		// ran during this cycle). Write no earlier than it, so a later
		// cycle cannot restore that same run's success over this result.
		at := a.eval.collectedAt
		if ok && r.at.After(at) {
			at = r.at
		}
		rows = append(rows, receiptRow{category: c.Name, state: state,
			at: at, ttl: ttl, missing: int32(len(a.eval.kept(c.Name)))})
	}
	return rows
}

func receiptRegistry() (names, prefixes []string) {
	for _, c := range findingcat.All() {
		if c.Prefix {
			prefixes = append(prefixes, c.Name)
		} else {
			names = append(names, c.Name)
		}
	}
	return names, prefixes
}

func receiptReason(state, reason string) string {
	switch state {
	case CoverageSuccess:
		return ""
	case CoverageDisabled:
		return "disabled"
	case "partial":
		return "incomplete"
	case CoverageFailed:
		if reason != "" {
			return reason
		}
		return "collection_failed"
	default:
		return "unavailable"
	}
}

// Prune retired names only. Other producers run on their own clocks.
func (a *Analyzer) writeReviewReceipts(ctx context.Context, rows []receiptRow) error {
	categories, states := make([]string, len(rows)), make([]string, len(rows))
	ats, ttls := make([]time.Time, len(rows)), make([]float64, len(rows))
	missing := make([]int32, len(rows))
	reasons := make([]string, len(rows))
	registered, prefixes := receiptRegistry()
	for i, r := range rows {
		categories[i], states[i], ats[i] = r.category, r.state, r.at
		ttls[i], missing[i] = r.ttl.Seconds(), r.missing
		reasons[i] = receiptReason(r.state, a.eval.reasons[r.category])
	}
	var ahead float64
	err := a.pool.QueryRow(ctx, receiptSQL, a.databaseName, a.eval.collectedAt,
		categories, states, ats, ttls, missing, receiptClockSkew, reasons,
		registered, prefixes).Scan(&ahead)
	if err != nil {
		return fmt.Errorf("record review producer receipts: %w", err)
	}
	if ahead > receiptClockSkew.Seconds() {
		a.logFn("WARN", "analyzer: review receipts: evidence is %.0fs ahead of the "+
			"database clock (allowed %s); those receipts are recorded failed: check "+
			"the sidecar's clock", ahead, receiptClockSkew)
	}
	return nil
}

// receiptSQL clamps evidence times to the database clock; one more than
// $8 ahead of it is recorded failed. A newer unsuccessful result
// supersedes a success, even when a late writer finishes out of order.
const receiptSQL = `/* pg_sage analyzer */
WITH r AS (
 SELECT name,state,at,ttl,miss,reason FROM unnest($3::text[],$4::text[],$5::timestamptz[],
   $6::float8[],$7::integer[],$9::text[]) AS u(name,state,at,ttl,miss,reason)
), gone AS (
 DELETE FROM sage.review_producer_receipt d WHERE d.database_name=$1
   AND d.category<>ALL($10::text[]) AND d.started_at<=least($2,statement_timestamp())
   AND NOT EXISTS (SELECT FROM unnest($11::text[]) AS p(prefix)
                   WHERE starts_with(d.category,p.prefix))
), put AS (
 INSERT INTO sage.review_producer_receipt AS old
  (database_name,category,version,state,started_at,finished_at,expires_at,uncovered,reason)
  SELECT $1, name,'cycle/1',
    CASE WHEN at>statement_timestamp()+$8::interval THEN 'failed' ELSE state END,
    least(at,statement_timestamp()),statement_timestamp(),
    least(at,statement_timestamp())+ttl*interval '1 second',miss,
    CASE WHEN at>statement_timestamp()+$8::interval THEN 'collection_failed' ELSE reason END
  FROM r
  ON CONFLICT(database_name,category) DO UPDATE SET
    state=excluded.state,started_at=excluded.started_at,finished_at=excluded.finished_at,
    expires_at=excluded.expires_at,uncovered=excluded.uncovered,version=excluded.version,
    reason=excluded.reason
  WHERE old.started_at<excluded.started_at OR
    (old.started_at=excluded.started_at AND old.state='success' AND excluded.state<>'success')
)
SELECT coalesce(extract(epoch FROM max(at)-statement_timestamp()),0)::float8 FROM r`

func (a *Analyzer) reviewRuleStatus(c findingcat.Category, cycleErr error) string {
	e := a.eval
	switch {
	case e.disabled[c.Name] ||
		c.Producer == "forecaster" && a.forecaster == nil ||
		c.Producer == "advisor" && a.advisor == nil:
		return "disabled"
	case cycleErr != nil || e.failed[c.Name]:
		return "failed"
	case len(e.kept(c.Name)) != 0:
		return "partial"
	case e.ok[c.Name]:
		return "success"
	default:
		return "unavailable"
	}
}
