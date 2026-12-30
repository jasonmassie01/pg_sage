package drill

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
)

// A physical backup includes every database. A sibling may have identical rows.
// Do not compare a registration alias or OIDs from independent clusters.
type restoreOrigin struct {
	system   int64
	database uint32
	name     string
}

func readOrigin(ctx context.Context, tx pgx.Tx) (restoreOrigin, error) {
	var o restoreOrigin
	err := tx.QueryRow(ctx, `/* pg_sage restore_drill v1 */
		SELECT s.system_identifier, d.oid, d.datname::text
		FROM pg_catalog.pg_database d CROSS JOIN pg_catalog.pg_control_system() s
		WHERE d.datname = pg_catalog.current_database()`).Scan(&o.system, &o.database, &o.name)
	if err != nil {
		return restoreOrigin{}, fmt.Errorf("cannot identify the database in the backup: %w", err)
	}
	return o, nil
}

func restoredDatabase(src, copy restoreOrigin) Invariant {
	inv := Invariant{Name: "database"}
	switch {
	case src.system == 0 || src.system != copy.system || src.database == 0 ||
		copy.database == 0 || src.name == "" || copy.name == "":
		inv.Status = StatusUnknown
		inv.Evidence = "Cannot compare database identities across clusters. Check the data."
	case src.database != copy.database || src.name != copy.name:
		inv.Status = StatusFail
		inv.Evidence = "The restored database differs from the source. Check the selected database."
	default:
		inv.Status = StatusPass
		inv.Evidence = "The database name and ID match in this physical copy."
	}
	return inv
}

func backupLimit(limit time.Duration) time.Duration {
	if limit == 0 {
		return config.BackupConfig{}.MaxAge()
	}
	return limit
}

func backupAge(start, ready, point time.Time, limit time.Duration) Invariant {
	limit = backupLimit(limit)
	inv := Invariant{Name: "backup_age", Status: StatusFail}
	switch {
	case start.IsZero() || ready.IsZero() || ready.Before(start) || limit < 0:
		inv.Evidence = "Check the drill clock and backup age limit."
	case point.IsZero():
		inv.Evidence = "The restore supplied no recovery point. Check the backup record."
	case point.After(ready):
		inv.Evidence = "The recovery point is in the future. Check the backup clock."
	case start.Sub(point) > limit:
		inv.Evidence = fmt.Sprintf("The backup was %s old at the request, over the %s limit. "+
			"Check the backup schedule.", start.Sub(point), limit)
	default:
		inv.Status = StatusPass
		inv.Evidence = fmt.Sprintf("The recovery point was within the %s backup age limit.", limit)
	}
	return inv
}

// The measured RPO remains the marker-to-point interval for historical clients.
// This separate description includes the age of the backup at the time of the drill.
func (r Result) summary() string {
	if !r.Passed || r.ID <= 0 || r.RecoveryPoint.IsZero() || r.RTOSeconds == nil {
		return ""
	}
	for _, inv := range r.Invariants {
		if inv.Name == "backup_age" && inv.Status == StatusPass {
			return r.markerSummary()
		}
	}
	return ""
}

func (r Result) markerSummary() string {
	duration := displaySeconds(*r.RTOSeconds)
	if r.RPOSeconds == nil {
		return "The drill took " + duration + " and the restored marker age is unknown."
	}
	start := r.RequestedAt.Truncate(time.Microsecond)
	gap := start.Sub(r.RecoveryPoint.Truncate(time.Microsecond)).Seconds() + *r.RPOSeconds
	for _, check := range r.Invariants {
		if check.Name == "marker" && check.Status == StatusPass && check.MarkerAt != nil {
			gap = start.Sub(*check.MarkerAt).Seconds()
			break
		}
	}
	if gap < 0 {
		return "The drill took " + duration + " and the latest marker followed the request."
	}
	return fmt.Sprintf("The drill took %s and the latest restored marker was %s old "+
		"when requested.", duration, displaySeconds(gap))
}

func displaySeconds(seconds float64) string {
	total := int64(math.Ceil(seconds))
	if total < 60 {
		return fmt.Sprintf("%d s", total)
	}
	if total < 3600 {
		return fmt.Sprintf("%d min %d s", total/60, total%60)
	}
	return fmt.Sprintf("%d h %d min %d s", total/3600, total%3600/60, total%60)
}
