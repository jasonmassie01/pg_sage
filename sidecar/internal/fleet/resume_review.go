package fleet

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ResumeReview binds a resume to the inventory shown at confirmation.
// The empty name used by the manager for the whole fleet must be explicit
// on the wire so a lost database parameter cannot broaden a request.
type ResumeReview struct {
	Scope          string         `json:"scope"`
	FleetStoppedAt *time.Time     `json:"fleet_stopped_at,omitempty"`
	Targets        []ResumeTarget `json:"targets"`
}

// ResumeTarget identifies one registered database. Standalone registrations
// have ID 0. The registration key distinguishes replacements even when
// the name, ID and timestamps are reused.
type ResumeTarget struct {
	Name            string     `json:"name"`
	DatabaseID      *int       `json:"database_id"`
	StoppedAt       *time.Time `json:"stopped_at,omitempty"`
	RegistrationKey string     `json:"registration_key"`
	StopKey         string     `json:"stop_key,omitempty"`
}

var (
	ErrInvalidResumeReview = errors.New("invalid resume review")
	ErrResumeChanged       = errors.New("resume context changed, refresh before deciding")
)

func (r ResumeReview) valid() bool {
	if r.Scope == "" || len(r.Targets) == 0 ||
		(r.FleetStoppedAt != nil && r.FleetStoppedAt.IsZero()) {
		return false
	}
	seen := make(map[string]bool, len(r.Targets))
	for _, db := range r.Targets {
		if db.Name == "" || db.Name == "all" || seen[db.Name] ||
			db.DatabaseID == nil || *db.DatabaseID < 0 {
			return false
		}
		if strings.TrimSpace(db.RegistrationKey) == "" || (r.Scope != "all" && db.StoppedAt == nil) ||
			(db.StoppedAt == nil && db.StopKey != "") ||
			(db.StoppedAt != nil && (db.StoppedAt.IsZero() || strings.TrimSpace(db.StopKey) == "")) {
			return false
		}
		seen[db.Name] = true
	}
	return true
}

func (db ResumeTarget) matches(inst *DatabaseInstance) bool {
	if inst == nil || inst.DatabaseID != *db.DatabaseID || inst.stopsPending != 0 ||
		inst.RegistrationKey() != db.RegistrationKey || inst.Stopped != (db.StoppedAt != nil) {
		return false
	}
	return !inst.Stopped || (inst.stopKey == db.StopKey && inst.StoppedAt.Equal(*db.StoppedAt))
}

// The lifecycle reservation fixes membership until publication of the result.
// The transition lock serializes releases. A new emergency stop still latches
// immediately under m.mu and takes precedence during the durable write.
func (m *DatabaseManager) ResumeReviewed(
	ctx context.Context, name, actor string, r ResumeReview,
) (int, error) {
	if ctx == nil || !r.valid() || actor == "" {
		return 0, ErrInvalidResumeReview
	}
	var changed int
	err := m.WithLifecycle(ctx, func(*LifecycleMutation) error {
		m.transitionMu.Lock()
		defer m.transitionMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		targets, err := m.reviewedTargets(name, r)
		if err != nil {
			return err
		}
		changed, err = m.releaseReviewed(ctx, targets, actor, r.FleetStoppedAt != nil)
		if err == nil && (changed != len(targets) || r.FleetStoppedAt != nil && m.FleetStopped()) {
			return ErrResumeChanged
		}
		return err
	})
	return changed, err
}

func (m *DatabaseManager) reviewedTargets(
	name string, r ResumeReview,
) ([]*DatabaseInstance, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if name != "" && m.fleetStop.Stopped {
		return nil, ErrFleetStopped
	}
	if name != "" && (name == "all" || r.Scope != name || len(r.Targets) != 1 ||
		r.Targets[0].Name != name) {
		return nil, ErrResumeChanged
	}
	if name == "" && (r.Scope != "all" || len(r.Targets) != len(m.instances)) {
		return nil, ErrResumeChanged
	}
	f := m.fleetStop
	if f.pending != 0 || f.Stopped != (r.FleetStoppedAt != nil) ||
		(f.Stopped && !f.At.Equal(*r.FleetStoppedAt)) {
		return nil, ErrResumeChanged
	}
	var targets []*DatabaseInstance
	for _, db := range r.Targets {
		inst := m.instances[db.Name]
		if !db.matches(inst) {
			return nil, ErrResumeChanged
		}
		// A running row is part of the roster, never a write target.
		if inst.Stopped {
			targets = append(targets, inst)
		}
	}
	// A failed meta write can leave only the stop on future members.
	if len(targets) == 0 && !f.Stopped {
		return nil, ErrResumeChanged
	}
	return targets, nil
}
