package checkup

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Overlay cycle evidence after the daily probes. A missing, failed or late
// receipt never renews an earlier success. Do not cache open findings here.
func Cycle(ctx context.Context, pool *pgxpool.Pool, db string, in *Input) error {
	if in.Receipts == nil {
		in.Receipts = map[string]Receipt{}
	}
	rows, err := pool.Query(ctx, `SELECT category,state,started_at,expires_at,uncovered,reason
 FROM sage.review_producer_receipt WHERE database_name=$1`, db)
	if err != nil {
		return fmt.Errorf("read check coverage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r Receipt
		var gaps int
		if err = rows.Scan(&id, &r.State, &r.At, &r.Expires, &gaps, &r.Reason); err != nil {
			return err
		}
		if gaps > 0 {
			r.State = "failed"
		}
		if !r.At.Before(in.Receipts[id].At) {
			in.Receipts[id] = r
		}
	}
	return rows.Err()
}

// Supply only the probes that belong to the longer scan. A finding check
// must use the live cycle coverage, never yesterday's count of open issues.
func Probes(results []rubric.CheckResult, now, first time.Time) map[string]Receipt {
	out := make(map[string]Receipt)
	for _, v := range results {
		_, id, ok := strings.Cut(v.Check, ".")
		if !ok {
			continue
		}
		at := now
		switch id {
		case "rls_exposure", "role_attributes", "definer_functions", "public_create",
			"shared_logins", "public_grants", "unmanaged_logins", "login_timeouts", "duplicate_index",
			"redundant_index", "unindexed_fk", "sequence_runway", "xid_runway", "multixact_runway":
			at = first
		case "no_primary_key", "int_pk", "fk_type_mismatch", "timestamp_no_tz", "serial_usage",
			"server_eol", "pending_restart", "upgrade_readiness", "disk_growth", "extension_drift":
		default:
			continue
		}
		if at.IsZero() {
			continue
		}
		state := "failed"
		switch v.Status {
		case rubric.StatusPass:
			state = "success"
		case rubric.StatusNotApplicable:
			state = "not_possible_here"
		case rubric.StatusWarn, rubric.StatusFail:
			state = "attention"
		}
		out[id] = Receipt{State: state, At: at, Expires: at.Add(3 * 24 * time.Hour)}
	}
	return out
}
