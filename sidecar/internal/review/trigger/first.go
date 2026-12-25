package trigger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// Coverage measures the same completed UTC hours the enrollment trigger reads.
type Coverage struct {
	Hours         int        `json:"hours"`
	RequiredHours int        `json:"required_hours"`
	WindowHours   int        `json:"window_hours"`
	OldestHour    *time.Time `json:"oldest_hour,omitempty"`
	Ready         bool       `json:"ready"`
}

func ReadCoverage(ctx context.Context, hist histstore.Store, now time.Time) (Coverage, error) {
	end := now.UTC().Truncate(time.Hour)
	window := int(EnrollmentWindow / time.Hour)
	c := Coverage{WindowHours: window, RequiredHours: (window*enrollmentCoveragePct + 99) / 100}
	err := readOnly(ctx, hist, func(st histstore.Store) error {
		return st.QueryRow(ctx, coverageSQL, end.Add(-EnrollmentWindow), end).
			Scan(&c.Hours, &c.OldestHour)
	})
	if err != nil {
		return Coverage{}, fmt.Errorf("read enrollment hours: %w", err)
	}
	if c.OldestHour != nil {
		oldest := c.OldestHour.UTC()
		c.OldestHour = &oldest
		c.Ready = EnrollmentReady(c.Hours, oldest, end)
	}
	return c, nil
}

type FirstReviewStatus struct {
	State      string
	FiredAt    *time.Time
	LastReview *time.Time
	Urgent     bool
}

type rowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Read one snapshot. A running or leased review and a waiting observation
// must never make an empty pending queue look like an invitation to start.
const firstStatusSQL = `/* pg_sage review trigger */
SELECT EXISTS (SELECT 1 FROM sage.review_investigation WHERE database_name=$1),
       EXISTS (SELECT 1 FROM sage.review_run WHERE database_name=$1
                AND status='running' AND kind='review'),
       EXISTS (SELECT 1 FROM sage.review_run WHERE database_name=$1
                AND status IN ('done','partial')),
       (SELECT max(finished_at) FROM sage.review_run WHERE database_name=$1
          AND kind='review' AND status IN ('done','partial')),
       EXISTS (SELECT 1 FROM sage.review_trigger WHERE database_name=$1
                AND kind='enrollment' AND dedupe_key='requested'),
       min(fired_at), COALESCE(bool_or(kind='pre_upgrade'),false)
  FROM sage.review_trigger WHERE database_name=$1 AND state IN ('fired','claimed')`

func firstStatus(ctx context.Context, db rowReader, name string) (FirstReviewStatus, error) {
	var v FirstReviewStatus
	var investigated, running, graded, requested bool
	err := db.QueryRow(ctx, firstStatusSQL, name).Scan(&investigated, &running, &graded,
		&v.LastReview, &requested, &v.FiredAt, &v.Urgent)
	if err != nil {
		return v, fmt.Errorf("read first review status: %w", err)
	}
	switch {
	case investigated:
		v.State = "reviewed"
	case running:
		v.State = "running"
	case v.FiredAt != nil:
		v.State = "queued"
	case requested:
		// The queue consumed this request while investigation was disabled.
		v.State = "unavailable"
	case !graded:
		v.State = "waiting_grade"
	default:
		v.State = "ready"
	}
	return v, nil
}

func (s *Store) FirstStatus(ctx context.Context, database string) (FirstReviewStatus, error) {
	if err := s.usable(); err != nil {
		return FirstReviewStatus{}, err
	}
	return firstStatus(ctx, s.pool, database)
}

// ErrFirstUnavailable is a policy decision, distinct from a database error.
var ErrFirstUnavailable = errors.New("the first investigation cannot be requested now")

// RequestFirst asks the leader for one review, without changing the coalescing
// window or claiming the trigger. The server supplies the authenticated actor.
func (s *Store) RequestFirst(ctx context.Context, database string, actor int) (bool, error) {
	if actor <= 0 {
		return false, fmt.Errorf("%w: a signed-in requester is required", ErrInvalid)
	}
	_, created, err := s.Fire(ctx, Trigger{Database: database, Kind: KindEnrollment,
		Key: "requested", Detail: map[string]any{"requested_by": actor}})
	return created, err
}

// Different enrollment sources have different durable dedupe keys. Serialize
// those sources for this database only, then check the queue in a fresh
// snapshot so a discovery race cannot schedule two first investigations.
func (s *Store) enroll(ctx context.Context, t Trigger) (int64, bool, error) {
	var id int64
	var created bool
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `/* pg_sage review trigger */
				SELECT pg_advisory_xact_lock(hashtextextended('sage.enroll.' || $1,0))`,
				t.Database)
			if err != nil {
				return fmt.Errorf("lock first review: %w", err)
			}
			if t.Key == "requested" {
				state, err := firstStatus(ctx, tx, t.Database)
				if err != nil || state.State == "queued" {
					return err
				}
				if state.State != "ready" {
					return ErrFirstUnavailable
				}
			} else {
				var requested bool
				err := tx.QueryRow(ctx, `/* pg_sage review trigger */
					SELECT EXISTS (SELECT 1 FROM sage.review_trigger
					 WHERE database_name=$1 AND kind='enrollment'
					   AND dedupe_key='requested')`, t.Database).Scan(&requested)
				if err != nil || requested {
					return err
				}
			}
			id, created, err = insertTrigger(ctx, tx, t)
			return err
		})
	return id, created, err
}
