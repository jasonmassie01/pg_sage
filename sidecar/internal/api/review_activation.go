package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

// Only expose effective behavior. Never forward configuration, provider
// credentials, raw queue details or another member's history.
type reviewActivation struct {
	Mode                string            `json:"mode,omitempty"`
	State               string            `json:"state"`
	CanRequest          bool              `json:"can_request"`
	IntervalHours       int               `json:"interval_hours"`
	ScheduleDays        int               `json:"schedule_days"`
	ModelPass           string            `json:"model_pass"`
	ModelRuns           int               `json:"model_runs"`
	ModelPossible       bool              `json:"model_possible"`
	FleetTriagePossible bool              `json:"fleet_triage_possible"`
	HashIdentifiers     bool              `json:"hash_identifiers"`
	MaxTokens           int               `json:"max_tokens"`
	MaxSeconds          int               `json:"max_seconds"`
	MaxSteps            int               `json:"max_steps"`
	MaxToolCalls        int               `json:"max_tool_calls"`
	CloneExperiments    bool              `json:"clone_experiments"`
	DiscoveryEnabled    bool              `json:"discovery_enabled"`
	NotBefore           *time.Time        `json:"not_before,omitempty"`
	CalendarAt          *time.Time        `json:"calendar_at,omitempty"`
	Coverage            *trigger.Coverage `json:"coverage,omitempty"`
}

const reviewFirstPath = "/api/v1/databases/{db}/review/first"

type reviewAccess struct {
	mgr        *fleet.DatabaseManager
	controller *config.ConfigController
}

func (a reviewAccess) policy(inst *fleet.DatabaseInstance) reviewActivation {
	cfg := a.mgr.Config()
	if a.controller != nil {
		cfg = a.controller.Active().Config
	}
	if cfg == nil {
		return reviewActivation{State: "unavailable"}
	}
	r := cfg.Review
	d := r.DeepReview
	global := cfg.LLM.Enabled
	v := reviewActivation{
		IntervalHours: r.MinIntervalHours, ScheduleDays: d.ScheduleDays,
		ModelPass: r.ModelPass, ModelRuns: r.ModelRuns, HashIdentifiers: r.HashIdentifiers,
		ModelPossible: global && inst.ConfigSnapshot().IsLLMEnabled() &&
			r.ModelPass != config.ReviewModelPassOff,
		FleetTriagePossible: global && r.Enabled && (cfg.IsFleet() || cfg.HasMetaDB()),
		MaxSeconds:          d.MaxSeconds, MaxSteps: d.MaxSteps, MaxToolCalls: d.MaxToolCalls,
		MaxTokens: d.MaxTokens, DiscoveryEnabled: d.DiscoveryEnabled,
		CloneExperiments: d.CloneExperiments,
	}
	switch {
	case !r.Enabled:
		v.Mode, v.State = "off", "disabled"
	case !d.Enabled:
		v.Mode, v.State = "grade_only", "disabled"
	case r.ProposalsAllowed():
		v.Mode = "approval"
	default:
		v.Mode = "report"
	}
	if v.State == "" && (a.mgr.FleetStopped() || a.mgr.InstanceStopped(inst)) {
		v.State = "stopped"
	}
	return v
}

// The regular grade remains usable if the queue or history cannot be read.
func (a reviewAccess) activation(ctx context.Context, inst *fleet.DatabaseInstance,
	user *auth.User, grade *reviewGradeResponse) reviewActivation {
	v := a.policy(inst)
	if v.State != "" {
		return v
	}
	// An open investigation polls frequently. Reuse the scoped grade read
	// instead of querying the first-review queue on each poll.
	if grade != nil {
		switch {
		case grade.InvestigationError != "":
			v.State = "unavailable"
		case grade.Investigation != nil:
			v.State = "reviewed"
		case grade.Running != nil && grade.Running.Kind == rubric.KindReview:
			v.State = "running"
		}
		if v.State != "" {
			return v
		}
	}
	err := v.read(ctx, inst)
	if err != nil {
		slog.Warn("first investigation readiness unavailable", "database", inst.Name, "error", err)
		v.State = "unavailable"
	}
	v.CanRequest = v.State == "ready" && user != nil && user.ID > 0 && user.Role == auth.RoleAdmin
	return v
}

func (v *reviewActivation) read(ctx context.Context, inst *fleet.DatabaseInstance) error {
	stop, err := executor.ReadStopState(ctx, inst.ControlPool())
	if err != nil {
		return err
	}
	if stop == executor.StopSet {
		v.State = "stopped"
		return nil
	}
	first, err := trigger.NewStore(inst.Pool).FirstStatus(ctx, inst.Name)
	if err != nil {
		return err
	}
	v.State = first.State
	if first.State == "queued" && !first.Urgent {
		when := first.FiredAt.UTC().Add(time.Duration(v.IntervalHours) * time.Hour)
		v.NotBefore = &when
	}
	if first.State != "ready" {
		return nil
	}
	if first.LastReview != nil {
		when := first.LastReview.UTC().AddDate(0, 0, v.ScheduleDays)
		v.CalendarAt = &when
		return nil
	}
	coverage, err := trigger.ReadCoverage(ctx, histstore.Resolve(inst.Pool), time.Now())
	if err != nil {
		return err
	}
	v.Coverage = &coverage
	return nil
}

// No settings, SQL, model choice, actor, database or timing overrides.
func emptyReviewRequest(r *http.Request) bool {
	if r.URL.RawQuery != "" {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 257))
	if err != nil || len(body) > 256 {
		return false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	return json.Unmarshal(body, &fields) == nil && fields != nil && len(fields) == 0
}

func (a reviewAccess) requestFirst(w http.ResponseWriter, r *http.Request) {
	inst, ok := packInstance(w, r, a.mgr)
	if !ok {
		return
	}
	if !emptyReviewRequest(r) {
		deny(w, "A first review takes no settings or parameters.", http.StatusBadRequest)
		return
	}
	user := UserFromContext(r.Context())
	if user == nil || user.ID <= 0 || user.Role != auth.RoleAdmin {
		deny(w, "A signed-in administrator must request the review.", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reviewGradeReadTimeout)
	defer cancel()
	v := a.activation(ctx, inst, user, nil)
	switch {
	case v.State == "unavailable":
		deny(w, "Review readiness is unavailable. Refresh and try again.",
			http.StatusServiceUnavailable)
		return
	case !v.CanRequest && v.State != "queued":
		firstReviewConflict(w)
		return
	}
	if a.mgr.GetInstance(inst.Name) != inst || a.mgr.FleetStopped() || a.mgr.InstanceStopped(inst) {
		firstReviewConflict(w)
		return
	}
	created, err := trigger.NewStore(inst.Pool).RequestFirst(ctx, inst.Name, user.ID)
	switch {
	case errors.Is(err, trigger.ErrFirstUnavailable):
		firstReviewConflict(w)
	case err != nil:
		slog.Error("request first review", "database", inst.Name, "error", err)
		deny(w, "Could not confirm the review request. Refresh to check the queue.",
			http.StatusServiceUnavailable)
	default:
		writeJSONStatus(w, http.StatusAccepted, map[string]any{"state": "queued", "created": created})
	}
}

func firstReviewConflict(w http.ResponseWriter) {
	deny(w, "A first investigation cannot be requested now. Refresh the review.",
		http.StatusConflict)
}
