package clone

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CleanupReport is a bounded read-only follow-up, separate from the
// adapter's initial acknowledgment. No provider identifiers, receipt
// names, labels, credentials or remote error bodies are included here.
type CleanupReport struct {
	Supported bool           `json:"supported"`
	Limited   bool           `json:"limited"`
	Checks    []CleanupCheck `json:"checks"`
}

type CleanupCheck struct {
	ReceiptID int64  `json:"receipt_id,string"`
	State     string `json:"state"`
}

const (
	maxCleanupChecks   = 8
	cleanupPassTimeout = 10 * time.Second
)

// Leave a grace period for asynchronous teardown. Do not inspect history
// indefinitely. Current claims on reused refs take precedence over even a
// matching resource name on an old closed receipt.
const recentCleanupSQL = `/* pg_sage verify_closed_clone v1 */
SELECT ` + receiptColumns + ` FROM sage.clone_instances c
WHERE c.deployment_id=$1::uuid AND c.adapter=$2 AND c.scope=$3 AND c.purpose=$4
  AND c.status='destroyed' AND c.ref IS NOT NULL AND c.ref<>''
  AND c.expires_at<=now() AND c.updated_at<=now()-interval '10 minutes'
  AND greatest(c.expires_at,c.updated_at)>=now()-interval '1 hour'
  AND NOT EXISTS (SELECT 1 FROM sage.clone_instances other
      WHERE other.adapter=c.adapter AND other.scope=c.scope AND other.ref=c.ref
        AND (other.id>c.id OR other.status IN ('creating','create_uncertain','ready','destroying')))
ORDER BY greatest(c.expires_at,c.updated_at) DESC,c.id DESC LIMIT $5`

func (s *ReceiptStore) recentCleanup(ctx context.Context, q ReapQuery) ([]Receipt, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNoReceiptStore
	}
	rows, err := s.pool.Query(ctx, recentCleanupSQL, q.Scope.DeploymentID, q.Scope.Adapter,
		q.Scope.Scope, q.Purpose, maxCleanupChecks+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Receipt
	for rows.Next() {
		r, err := scanReceipt(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// VerifyCleanup checks recent expired, closed receipts without touching
// any resource or receipt. It never adopts a resource found by name.
func (r Reaper) VerifyCleanup(ctx context.Context) (CleanupReport, error) {
	q := r.query()
	if err := q.validate(); err != nil {
		return CleanupReport{}, err
	}
	if r.Provider == nil {
		return CleanupReport{}, errors.New("clone reaper: provider is required")
	}
	report := CleanupReport{Checks: []CleanupCheck{}}
	reader := cleanupReaderFor(r.Provider)
	if reader == nil {
		return report, nil
	}
	report.Supported = true
	ctx, cancel := context.WithTimeout(ctx, cleanupPassTimeout)
	defer cancel()
	rows, err := r.Store.recentCleanup(ctx, q)
	if err != nil {
		report.Limited = true
		return report, cleanupFailure{"closed receipt check", err}
	}
	if len(rows) > maxCleanupChecks {
		rows = rows[:maxCleanupChecks]
		report.Limited = true
	}
	for _, receipt := range rows {
		if ctx.Err() != nil {
			report.Limited = true
			return report, ctx.Err()
		}
		state := r.closedState(ctx, reader, receipt)
		if state == cleanupUnknown {
			report.Limited = true
		}
		report.Checks = append(report.Checks, CleanupCheck{receipt.ID, state})
	}
	return report, ctx.Err()
}

func (r Reaper) closedState(ctx context.Context, reader cleanupReader, receipt Receipt) string {
	// The closed-page query excludes bound replacements. An unbound
	// replacement still makes the generated provider name ambiguous.
	if err := checkPendingNames(ctx, r.Store.pool, receipt); err != nil {
		if errors.Is(err, errCleanupIdentity) {
			return cleanupConflict
		}
		return cleanupUnknown
	}
	return inspectCleanup(ctx, reader, receipt)
}

func reportWithCleanup(ctx context.Context, r Reaper, report ReapReport) (ReapReport, error) {
	if err := ctx.Err(); err != nil {
		return report, err
	}
	checks, err := r.VerifyCleanup(ctx)
	report.Cleanup = checks
	for _, check := range checks.Checks {
		if check.State == cleanupPresent {
			// The existing command deduplicates by deployment and receipt
			// ID. Transient failures must not consume that warning key.
			report.FindFailed[check.ReceiptID] = fmt.Errorf("%w: expired receipt is closed "+
				"but the provider still reports its resource. Verify cleanup in the provider",
				ErrCloneLeftBehind)
		}
	}
	return report, err
}
