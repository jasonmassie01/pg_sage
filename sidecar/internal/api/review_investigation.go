package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/followup"
	"github.com/pg-sage/sidecar/internal/review/handoff"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

type reviewRecord struct {
	*coordinator.View
	Followup *followup.Report  `json:"followup,omitempty"`
	Handoff  handoff.Brief     `json:"handoff"`
	WhyNow   []trigger.Trigger `json:"why_now"`
}

// Grade and investigation IDs differ when an older review is still waiting.
func investigationRecord(ctx context.Context, p *pgxpool.Pool, db string, v *coordinator.View) (
	*reviewRecord, error) {
	rows, err := reviewTriggers(ctx, p, db, v.RunID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	b := handoff.Build(db, v, now)
	r := &reviewRecord{View: v, WhyNow: rows, Handoff: b}
	// Build links only a matching revision on this run, query and physical
	// database. The history store independently checks its partition binding.
	if l := v.Plan; l != nil && b.PlanID != "" && b.Comparison != nil {
		req := followup.Request{HistoryID: v.HistoryID, QueryID: b.Comparison.QueryID,
			ExecutedAt: l.ExecutedAt, RolledBackAt: l.RolledBackAt, Now: now,
			ActionOutcome: l.ActionOutcome, StepState: l.StepState}
		if l.ActionID != nil {
			req.ActionID = *l.ActionID
		}
		r.Followup = followup.Read(ctx, histstore.Resolve(p), req)
		r.Handoff = b.WithFollowup(r.Followup)
	}
	return r, nil
}

func reviewTriggers(ctx context.Context, p *pgxpool.Pool, db string, id int64) (
	[]trigger.Trigger, error) {
	rows, err := trigger.NewStore(p).WhyNow(ctx, id)
	if err != nil {
		return nil, err
	}
	scoped := make([]trigger.Trigger, 0, len(rows))
	for _, row := range rows {
		if row.Database == db && row.RunID == id {
			scoped = append(scoped, row)
		}
	}
	return scoped, nil
}

// Reads and mutations accept the same canonical decimal path segment.
func reviewPathID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0 && strconv.FormatInt(id, 10) == raw
}

// Only explicit POST routes can select these operations. None accepts
// caller-provided evidence or approvals. Resume requests a fresh bounded read.
func reviewInvestigationHandler(mgr *fleet.DatabaseManager, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inst, ok := packInstance(w, r, mgr)
		if !ok {
			return
		}
		id, valid := reviewPathID(r.PathValue("id"))
		if !valid {
			deny(w, "a positive run ID is required", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reviewGradeReadTimeout)
		defer cancel()
		err := coordinator.Control(ctx, inst.Pool, inst.Name, id, action)
		switch {
		case errors.Is(err, coordinator.ErrTransition):
			deny(w, "The investigation cannot make this transition. Refresh its status.",
				http.StatusConflict)
		case err != nil:
			slog.Error("review control failed", "database", inst.Name, "operation", action,
				"run", id, "error", err)
			deny(w, "The investigation could not be updated", http.StatusInternalServerError)
		default:
			jsonResponse(w, map[string]any{"run_id": id, "accepted": action})
		}
	}
}

// Reading an investigation neither marks a grade viewed nor wakes its observer.
// The shared viewer gate checks current grants before resolving the target pool.
func reviewHistoryHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, valid := reviewPathID(r.PathValue("id"))
		if !valid {
			deny(w, "a positive decimal run ID is required", http.StatusBadRequest)
			return
		}
		inst, ok := packInstance(w, r, mgr)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reviewGradeReadTimeout)
		defer cancel()
		view, err := coordinator.ByID(ctx, inst.Pool, inst.Name, id)
		var record *reviewRecord
		if err == nil && view != nil {
			record, err = investigationRecord(ctx, inst.Pool, inst.Name, view)
		}
		switch {
		case err != nil:
			slog.Error("read review investigation", "database", inst.Name, "run", id, "error", err)
			deny(w, "Investigation status unavailable", http.StatusServiceUnavailable)
		case view == nil:
			deny(w, "Investigation not found", http.StatusNotFound)
		default:
			jsonResponse(w, record)
		}
	}
}
