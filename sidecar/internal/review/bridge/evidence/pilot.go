// Package evidence derives a read-only index decision from scoped live observations.
// The same derivation is used for review, proposal, approval and preflight.
package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pilot is a read-only decision receipt. Its digest includes the evidence
// window, exact signed query ID, decision and any proposed operation. It
// carries neither an executable plan nor an approval token.
type Pilot struct {
	PhysicalDatabase string       `json:"physical_database"`
	DatabaseOID      uint32       `json:"database_oid"`
	Status           string       `json:"status"`
	Database         string       `json:"database"`
	RunID            int64        `json:"run_id"`
	QueryID          string       `json:"query_id"`
	Calls            int64        `json:"calls"`
	Ratio            float64      `json:"ratio"`
	From             time.Time    `json:"from"`
	To               time.Time    `json:"to"`
	Revision         string       `json:"revision,omitempty"`
	AdvisoryOnly     bool         `json:"advisory_only"`
	Decision         string       `json:"decision"`
	EvidenceIDs      []string     `json:"evidence_ids"`
	Alternatives     []string     `json:"alternatives"`
	Limitations      []string     `json:"limitations"`
	Proposal         *IndexAdvice `json:"proposal,omitempty"`
	Conflict         *LockedIndex `json:"conflict,omitempty"`
}

// KeyAttribute binds each key position to its catalog identity at observation.
type KeyAttribute struct {
	Name         string `json:"name"`
	Number       int16  `json:"attnum"`
	TypeOID      uint32 `json:"type_oid"`
	TypeMod      int32  `json:"type_mod"`
	CollationOID uint32 `json:"collation_oid"`
	NotNull      bool   `json:"not_null"`
}

type IndexAdvice struct {
	TableOID       uint32         `json:"table_oid"`
	KeyAttributes  []KeyAttribute `json:"key_attributes"`
	FindingID      string         `json:"finding_id"`
	Target         string         `json:"target"`
	SQL            string         `json:"sql"`
	RollbackSQL    string         `json:"rollback_sql"`
	ExpectedEffect string         `json:"expected_effect"`
	Verification   string         `json:"verification"`
	Prerequisites  string         `json:"prerequisites"`
	Abort          string         `json:"abort"`
	Recovery       string         `json:"recovery"`
}

func Build(ctx context.Context, tx pgx.Tx, database string, run, attempt int64, query string,
	calls int64, ratio float64, from, to time.Time) (Pilot, error) {
	return Recheck(ctx, tx, database, run, attempt, query, calls, ratio, from, to, "")
}

// Recheck regenerates the decision for the requested revision. A lock alone
// returns the comparable receipt with ErrTargetBusy, never an authorization.
func Recheck(ctx context.Context, tx pgx.Tx, database string, run, attempt int64, query string,
	calls int64, ratio float64, from, to time.Time, revision string) (Pilot, error) {
	p, _, err := Assess(ctx, tx, database, run, attempt, query, calls, ratio, from, to, revision)
	return p, err
}

// Assess returns advisory planner context separately from the revision-bound operation.
func Assess(ctx context.Context, tx pgx.Tx, database string, run, attempt int64, query string,
	calls int64, ratio float64, from, to time.Time, revision string) (Pilot, *Planner, error) {
	p := Pilot{RunID: run, Status: "observe", AdvisoryOnly: true, Database: database,
		QueryID: query, Calls: calls, Ratio: ratio, From: from.UTC(), To: to.UTC(),
		EvidenceIDs: []string{fmt.Sprintf("review/%d/discovery/%d/query/%s",
			run, attempt, query)},
		Decision: "Keep observing. No current regression finding matches these measurements.",
		Alternatives: []string{
			"Compare plans and parameter distributions over another matched period.",
			"Check lock waits, deployments and changes in transaction volume."},
		Limitations: []string{
			"Two hourly means cannot distinguish an access path change from contention.",
			"No experiment ran. Benefits, write overhead and production safety remain unverified."},
	}
	var estimate Planner
	lock := inspect(ctx, tx, &p, revision != "", &estimate)
	if lock != nil && lock != ErrTargetBusy {
		return Pilot{}, nil, lock
	}
	current, err := p.withRevision()
	if err != nil {
		return Pilot{}, nil, err
	}
	if revision != "" && revision != current.Revision && p.Proposal != nil {
		// Reconstruct only the exact former disclosure. No stored proposal
		// text is copied into the recheck or trusted as an operation.
		prior := *p.Proposal
		prior.Verification = watchTerms(legacyWatchSamples)
		p.Proposal = &prior
		old, err := p.withRevision()
		if err != nil {
			return Pilot{}, nil, err
		}
		if old.Revision == revision {
			current = old
		}
	}
	if estimate.State == "" {
		return current, nil, lock
	}
	estimate.Revision = current.Revision
	return current, &estimate, lock
}

func (p Pilot) withRevision() (Pilot, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return Pilot{}, err
	}
	p.Revision = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

const (
	currentWatchSamples = 15
	legacyWatchSamples  = 30
)

// WatchSamples is called only after a complete comparison with a freshly
// rederived receipt. Preserve the old threshold even if its first proposal
// is created after an upgrade. Never parse a count from supplied text.
func (a IndexAdvice) WatchSamples() int {
	if a.Verification == watchTerms(legacyWatchSamples) {
		return legacyWatchSamples
	}
	return currentWatchSamples
}

func watchTerms(samples int) string {
	return "The watch measures this query for up to 60 minutes. " +
		fmt.Sprintf("Each side needs at least %d samples and 30 calls. ", samples) +
		"Shared buffer accesses (hits plus reads) per call must not rise by more than 10%. " +
		"A missing or zero baseline prevents a percentage comparison. " +
		"Manually compare peer workloads over matched periods."
}

func (p *Pilot) recommend(c indexCandidate, target indexTarget) {
	p.Status = "proposed"
	p.Decision = "Review the existing index recommendation in isolation before any change."
	p.Proposal = &IndexAdvice{FindingID: c.id, Target: c.table,
		TableOID: target.oid, KeyAttributes: target.keys, SQL: c.ddl, RollbackSQL: c.drop,
		ExpectedEffect: "Lower mean execution time per call for query " + p.QueryID + ".",
		Verification:   watchTerms(currentWatchSamples),
		Prerequisites: "Recheck table OID, key attributes and locks. " +
			"Confirm plan usage, write cost, disk and replication headroom. " +
			"Require a maintenance window, resource limits and separate approval.",
		Abort: "Stop on excess lock waits, replication lag or disk pressure. " +
			"Check peer writes manually and stop if they slow down.",
		Recovery: "If measurements show a regression, approval permits the plan to automatically " +
			"remove only the new index after checking its identity and ownership. " +
			"Removing it cannot undo elapsed time or write overhead."}
}
