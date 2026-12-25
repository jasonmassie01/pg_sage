package api

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func sessionCandidate(c cases.Case) (int, string) {
	if c.State != cases.StateOpen || c.SourceType != cases.SourceFindingType ||
		len(c.SourceIDs) != 1 || len(c.Evidence) == 0 ||
		!strings.HasPrefix(c.ID, "finding:"+c.DatabaseName+":lock_chain:lock:") {
		return 0, ""
	}
	gen, _ := c.Evidence[0].Detail["signal_generation"].(string)
	id, err := strconv.Atoi(c.SourceIDs[0])
	if err != nil || id <= 0 || gen == "" {
		return 0, ""
	}
	return id, gen
}

func (h *homeSnapshot) readSessionReviews(ctx context.Context,
	mgr *fleet.DatabaseManager, report casesReport) {
	user := UserFromContext(ctx)
	if user == nil || user.ID <= 0 || !auth.RoleAtLeast(user.Role, auth.RoleOperator) ||
		mgr == nil || len(report.Cases) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	for _, c := range report.Cases {
		if ctx.Err() != nil || len(h.SessionReviews) >= 4 {
			return
		}
		id, gen := sessionCandidate(c)
		if id == 0 || !h.mayReviewSession(ctx, mgr, user, c.DatabaseName) {
			continue
		}
		inst, err := mgr.ActionTarget(c.DatabaseName)
		if err != nil || inst == nil || inst.Executor == nil || mgr.InstanceStopped(inst) {
			continue
		}
		if review := inst.Executor.ReviewLock(ctx, inst.Name, id, gen); review != nil {
			h.SessionReviews = append(h.SessionReviews, *review)
		}
	}
}

func (h *homeSnapshot) mayReviewSession(ctx context.Context, mgr *fleet.DatabaseManager,
	u *auth.User, name string) bool {
	for _, row := range h.Databases {
		if row.Name != name || row.State == "unreachable" {
			continue
		}
		if a := databaseAuthzFrom(ctx); a != nil {
			role, err := a.roleOn(ctx, u, name)
			return err == nil && auth.RoleAtLeast(role, auth.RoleOperator)
		}
		return mgr.GetInstance(name) != nil
	}
	return false
}
