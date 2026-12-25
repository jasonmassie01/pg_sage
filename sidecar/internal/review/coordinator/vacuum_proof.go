package coordinator

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

// VacuumCheck applies only to the historical example selected in the signal.
// A pointer distinguishes a measured zero or false from absent evidence.
type VacuumCheck struct {
	State          string     `json:"state"`
	Detail         string     `json:"detail"`
	ObservedAt     *time.Time `json:"observed_at,omitempty"`
	HistoryAt      *time.Time `json:"history_at,omitempty"`
	DeadRows       *int64     `json:"dead_rows,omitempty"`
	Threshold      *float64   `json:"threshold,omitempty"`
	Base           *int64     `json:"base,omitempty"`
	Scale          *float64   `json:"scale,omitempty"`
	MaxThreshold   *int64     `json:"max_threshold,omitempty"`
	Automatic      *bool      `json:"automatic,omitempty"`
	Active         *bool      `json:"active,omitempty"`
	WaitingForLock *bool      `json:"waiting_for_lock,omitempty"`
	LastVacuumAt   *time.Time `json:"last_vacuum_at,omitempty"`
}

type vacuumHistory struct {
	oid           uint32
	schema, table string
	last, epoch   time.Time
	peak          int64
}

// Only a fresh sealed pack with a measured epoch on this history placement
// can authorize pairing. Never look up an object by its display name alone.
func (e *episode) vacuumTarget(p *workpack.Pack, av workpack.Autovacuum, s *Signal) vacuumHistory {
	if p == nil || e.Pack == "" || e.Pack != p.ContentSHA256 || p.Manifest.Database != e.Database {
		return vacuumHistory{}
	}
	epoch := p.RelationEpochFor(e.Pool)
	if epoch.IsZero() {
		return vacuumHistory{}
	}
	for _, f := range av.Tables {
		if f.ID != s.Evidence {
			continue
		}
		schema, table, ok := strings.Cut(f.Table, ".")
		if !ok || schema == "" || table == "" || strings.Contains(table, ".") ||
			f.ID != "table/av/"+f.Table {
			break
		}
		a, b, c, valid := recentDeadRows(f, av.Days)
		if !valid || a >= b || b >= c || float64(c) != s.Values["last_dead_rows"] {
			break
		}
		h := f.History
		if epoch.After(h.First) || h.First.Before(p.Window.From) || !h.Last.Before(p.Window.To) ||
			h.Last.UTC().Format(time.DateOnly) != av.Days[len(av.Days)-1] {
			break
		}
		return vacuumHistory{oid: h.OID, schema: schema, table: table,
			last: h.Last, epoch: epoch, peak: c}
	}
	return vacuumHistory{}
}

// The optional check shares the episode's call budget. Retain the four
// calls held back by reserveModel. A read failure leaves the historical
// signal intact. Claim loss and parent cancellation still stop the episode.
func (e *episode) checkVacuum(ctx context.Context, p *workpack.Pack, av workpack.Autovacuum,
	s *Signal) error {
	if s.State != "rising" {
		return nil
	}
	h := e.vacuumTarget(p, av, s)
	s.Current = &VacuumCheck{State: "unknown"}
	s.Next = "Confirm the current table and statistics epoch before acting on the trend."
	if h.oid == 0 {
		s.Current.Detail = "The historical example lacks a matching fresh database and epoch."
		return nil
	}
	at := h.last.UTC()
	s.Current.HistoryAt = &at
	if e.Calls <= 4 {
		s.Current.Detail = "The investigation has no spare read for this table."
		return nil
	}
	// Never queue optional work behind model reads. The reservation checks
	// the lease after admission, and the catalog rechecks it in the read.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case reviewReadSlots <- struct{}{}:
		defer func() { <-reviewReadSlots }()
	default:
		s.Current.Detail = "The review readers were busy during this check."
		return nil
	}
	if err := e.reserve(ctx, 1, 0); err != nil {
		return err
	}
	row, err := e.readVacuum(ctx, h)
	if err != nil {
		s.Current.Detail = vacuumError(err)
		return ctx.Err()
	}
	s.Current = assessVacuum(h, row)
	s.Next = vacuumNext(s.Current)
	return nil
}

func vacuumError(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "The current database, role or history binding could not be confirmed."
	case errors.Is(err, context.DeadlineExceeded):
		return "The live catalog check timed out."
	case errors.As(err, &pg):
		switch pg.Code {
		case "42501":
			return "The current role cannot read the required catalog statistics."
		case "55P03", "57014":
			return "The live catalog check timed out."
		}
	}
	return "Current table statistics were unavailable during this review."
}

func vacuumNext(c *VacuumCheck) string {
	switch c.State {
	case "changed_identity":
		return "Collect a fresh history for the current table before comparing estimates."
	case "changed_epoch":
		return "Use a fresh trend after the statistics reset or server restart."
	case "resolved_since":
		return "No repeat cleanup is indicated by this old estimate alone. Check other rising tables."
	case "active":
		return "Let this worker finish and compare the next recorded estimate."
	case "blocked":
		return "Inspect the lock queue for this table before considering another cleanup."
	case "current_pressure":
		if c.Automatic != nil && !*c.Automatic {
			return "Confirm who owns cleanup for this table and check the maintenance schedule."
		}
		return "Check worker availability and old transactions for this table."
	case "below_threshold":
		return "Check the next estimate for this table. Insert and freeze triggers differ."
	}
	return "Confirm recent table statistics before acting on the historical estimate."
}

// PostgreSQL tests the dead-tuple trigger using float4 on both sides,
// taking a never-counted relation as zero. PG18 adds an optional maximum.
// This comparison cannot establish insert or anti-wraparound eligibility.
func deadThreshold(r vacuumReading) (float64, bool) {
	if r.scale < 0 || r.base < 0 || r.tuples < -1 || math.IsNaN(r.scale) || math.IsNaN(r.tuples) ||
		math.IsInf(r.scale, 0) || math.IsInf(r.tuples, 0) {
		return 0, false
	}
	trigger := float32(r.base) + float32(r.scale)*float32(max(0, r.tuples))
	if r.maxThreshold != nil {
		limit := *r.maxThreshold
		if limit < -1 {
			return 0, false
		}
		if limit >= 0 {
			trigger = min(trigger, float32(limit))
		}
	}
	return float64(trigger), trigger >= 0 && trigger <= math.MaxFloat32
}

func assessVacuum(h vacuumHistory, r vacuumReading) *VacuumCheck {
	at, last := r.at.UTC(), h.last.UTC()
	c := &VacuumCheck{State: "unknown", Detail: "A recent comparable table estimate is unavailable."}
	if h.oid == 0 || at.IsZero() || last.IsZero() || !at.After(last) || at.Sub(last) > 48*time.Hour {
		return c
	}
	c.ObservedAt, c.HistoryAt = &at, &last
	switch {
	case !r.identity:
		c.State = "changed_identity"
		c.Detail = "The original table identity no longer matches the catalog."
		return c
	case r.epoch.IsZero() || h.epoch.IsZero():
		return c
	case !h.epoch.Equal(r.epoch):
		c.State = "changed_epoch"
		c.Detail = "The current statistics epoch differs from the historical sample."
		return c
	}
	threshold, ok := deadThreshold(r)
	if !ok || !r.stats || r.dead < 0 || r.epoch.After(last) {
		return c
	}
	if r.lastVacuum != nil {
		seen := r.lastVacuum.UTC()
		if seen.After(at) {
			return c
		}
		// A clean restart can preserve a vacuum timestamp from an older epoch.
		if !seen.Before(r.epoch) {
			c.LastVacuumAt = &seen
		}
	}
	c.DeadRows, c.Threshold, c.Base, c.Scale = &r.dead, &threshold, &r.base, &r.scale
	c.MaxThreshold, c.Automatic = r.maxThreshold, &r.automatic
	c.Active, c.WaitingForLock = r.active, r.wait
	c.classify(h)
	return c
}

func (c *VacuumCheck) classify(h vacuumHistory) {
	switch {
	case c.Active != nil && *c.Active:
		c.State = "active"
		c.Detail = "A vacuum worker was processing this table at the check."
		if c.WaitingForLock != nil && *c.WaitingForLock {
			c.State = "blocked"
			c.Detail = "A vacuum worker on this table was waiting for a lock."
		}
	case float32(*c.DeadRows) > float32(*c.Threshold):
		c.State = "current_pressure"
		c.Detail = "This table exceeded its dead-row threshold at the check."
	case c.LastVacuumAt != nil && c.LastVacuumAt.After(h.last) && *c.DeadRows < h.peak:
		c.State = "resolved_since"
		c.Detail = "A later vacuum was recorded. This table's estimate fell to or below its trigger."
	default:
		c.State = "below_threshold"
		c.Detail = "This table was at or below its dead-row trigger. Cleanup is unconfirmed."
	}
	if !*c.Automatic {
		c.Detail += " Routine autovacuum is disabled for this table."
	}
}
