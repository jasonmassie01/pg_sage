package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/mcp"
)

// Plan decision handlers. Approvals and resume require the hash the
// person saw. Reject, cancel and resume also accept a reviewed revision.

const maxPlanBody = 16 << 10

// decodePlanBody reads a decision body; an empty body is invalid unless
// optional.
func decodePlanBody(w http.ResponseWriter, r *http.Request, out any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPlanBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(out)
	if err == nil || (optional && errors.Is(err, io.EOF)) {
		return true
	}
	denyCode(w, "invalid JSON body", "invalid_request", http.StatusBadRequest)
	return false
}

// decisionVia is where the caller decides: a token caller (the CLI or a
// script) says cli or api (api by default); a signed-in caller ui or api
// (ui by default). Another channel is refused, so a token cannot claim a
// person clicked in the dashboard.
func decisionVia(w http.ResponseWriter, r *http.Request, asked string) (changeplan.Via, bool) {
	_, token := mcp.PrincipalFromContext(r.Context())
	allowed, fallback := []changeplan.Via{changeplan.ViaUI, changeplan.ViaAPI}, changeplan.ViaUI
	if token {
		allowed, fallback = []changeplan.Via{changeplan.ViaCLI, changeplan.ViaAPI},
			changeplan.ViaAPI
	}
	if asked == "" {
		return fallback, true
	}
	for _, v := range allowed {
		if string(v) == asked {
			return v, true
		}
	}
	denyCode(w, "via "+strconv.Quote(asked)+" is not allowed for this caller",
		changeplan.CodeInvalidVia, http.StatusBadRequest)
	return "", false
}

func (h *planHandlers) approve(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.planTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		PlanHash       string `json:"plan_hash"`
		Mode           string `json:"mode"`
		UpTo           int    `json:"up_to"`
		ActionOrdinals []int  `json:"action_ordinals"`
		Via            string `json:"via"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	via, ok := decisionVia(w, r, req.Via)
	if !ok {
		return
	}
	d := changeplan.Decision{PlanHash: strings.TrimSpace(req.PlanHash),
		Mode: changeplan.Mode(req.Mode), UpTo: req.UpTo, Via: via,
		ActionOrdinals: req.ActionOrdinals}
	if values := r.Header.Values("X-Pg-Sage-Reviewed-Steps"); len(values) != 0 {
		if len(values) != 1 || values[0] == "" || len(values[0]) > 3*changeplan.MaxSteps {
			denyCode(w, "invalid reviewed steps", "invalid_request", http.StatusBadRequest)
			return
		}
		d.ProposedOnly, d.ReviewedSteps = true, values[0]
	}
	if err := d.Check(); err != nil {
		writePlanError(w, r, "approve plan", err)
		return
	}
	a, err := h.stores(inst).ApproveWith(r.Context(), id, d, UserFromContext(r.Context()).ID)
	if err != nil {
		writePlanError(w, r, "approve plan", err)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "database": inst.Name, "plan_id": id,
		"status": changeplan.StatusApproved, "approval": a})
}

func (h *planHandlers) approveStep(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.planTarget(w, r)
	if !ok {
		return
	}
	stepID, err := strconv.ParseInt(r.PathValue("step"), 10, 64)
	if err != nil || stepID <= 0 {
		denyCode(w, "invalid step id", "invalid_request", http.StatusBadRequest)
		return
	}
	var req struct {
		PlanHash string `json:"plan_hash"`
		Via      string `json:"via"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	via, ok := decisionVia(w, r, req.Via)
	if !ok {
		return
	}
	if strings.TrimSpace(req.PlanHash) == "" {
		denyCode(w, "plan_hash is required", changeplan.CodeHashRequired,
			http.StatusBadRequest)
		return
	}
	sa, err := h.stores(inst).ApproveStep(r.Context(), id, stepID,
		strings.TrimSpace(req.PlanHash), UserFromContext(r.Context()).ID, via)
	if err != nil {
		writePlanError(w, r, "approve plan step", err)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "database": inst.Name, "plan_id": id,
		"step_approval": sa})
}

// time.Parse also accepts comma fractions, excess subsecond digits and
// some invalid offsets. Only accept the timestamp syntax used in plan detail.
var reviewedPlanPattern = regexp.MustCompile(
	`^([0-9a-f]{64})@([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}` +
		`(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9]))$`)

func reviewedPlanContext(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	values := r.Header.Values("X-Pg-Sage-Reviewed-Plan")
	if len(values) == 0 {
		return r.Context(), true
	}
	if len(values) == 1 {
		m := reviewedPlanPattern.FindStringSubmatch(values[0])
		if m != nil && m[1] != strings.Repeat("0", 64) {
			at, err := time.Parse(time.RFC3339Nano, m[2])
			if err == nil && !at.IsZero() && at.Year() > 0 {
				return changeplan.WithReviewedPlan(r.Context(), m[1], at), true
			}
		}
	}
	denyCode(w, "invalid reviewed plan", "invalid_request", http.StatusBadRequest)
	return nil, false
}

func (h *planHandlers) reject(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.planTarget(w, r)
	if !ok {
		return
	}
	ctx, ok := reviewedPlanContext(w, r)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		denyCode(w, "reason is required", changeplan.CodeReasonRequired,
			http.StatusBadRequest)
		return
	}
	err := h.stores(inst).Reject(ctx, id, req.Reason, UserFromContext(ctx).ID)
	h.answerEnd(w, r, inst.Name, id, "reject plan", changeplan.StatusRejected, err)
}

func (h *planHandlers) resume(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.planTarget(w, r)
	if !ok {
		return
	}
	ctx, ok := reviewedPlanContext(w, r)
	if !ok {
		return
	}
	var req struct {
		PlanHash string `json:"plan_hash"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	if strings.TrimSpace(req.PlanHash) == "" {
		denyCode(w, "plan_hash is required", changeplan.CodeHashRequired,
			http.StatusBadRequest)
		return
	}
	err := h.stores(inst).Resume(ctx, id, strings.TrimSpace(req.PlanHash), UserFromContext(ctx).ID)
	h.answerEnd(w, r, inst.Name, id, "resume plan", changeplan.StatusRunning, err)
}

func (h *planHandlers) cancel(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.planTarget(w, r)
	if !ok {
		return
	}
	ctx, ok := reviewedPlanContext(w, r)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if !decodePlanBody(w, r, &req, true) {
		return
	}
	err := h.stores(inst).Cancel(ctx, id, req.Reason, UserFromContext(ctx).ID)
	h.answerEnd(w, r, inst.Name, id, "cancel plan", changeplan.StatusCancelled, err)
}

// answerEnd answers a reject, resume or cancel: the plan's new status, or
// the refusal.
func (h *planHandlers) answerEnd(w http.ResponseWriter, r *http.Request, database string,
	id int64, op string, status changeplan.Status, err error) {
	if err != nil {
		writePlanError(w, r, op, err)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "database": database, "plan_id": id,
		"status": status})
}

// planRefusals maps the store's refusals to their status, code and the
// message the caller sees.
var planRefusals = []struct {
	err    error
	status int
	code   string
	msg    string
}{
	{changeplan.ErrNotFound, http.StatusNotFound, "not_found", "plan not found"},
	{changeplan.ErrStaleHash, http.StatusConflict, "content_changed",
		"the plan changed after it was shown; review it again"},
	{changeplan.ErrHashMismatch, http.StatusConflict, "content_changed",
		"the plan's rows no longer match its approval; review it again"},
	{changeplan.ErrPriorChanged, http.StatusConflict, "approvals_changed",
		"separate approvals changed. Review the plan again"},
	{changeplan.ErrNotApproved, http.StatusConflict, "not_approved",
		"the plan has no live approval"},
	{changeplan.ErrNotApprovable, http.StatusConflict, "not_pending",
		"the plan is not awaiting approval in its status"},
	{changeplan.ErrNotRejectable, http.StatusConflict, "not_pending",
		"only a proposed plan can be rejected"},
	{changeplan.ErrStepNotApprovable, http.StatusConflict, "step_not_pending",
		"the step has started or ended; only a waiting step can be approved"},
	{changeplan.ErrNotResumable, http.StatusConflict, "not_halted",
		"only a halted plan can be resumed"},
	{changeplan.ErrNotCancellable, http.StatusConflict, "not_cancellable",
		"only an approved or halted plan, or a running one with no step in flight, can " +
			"be cancelled; a step in flight ends first, or use the emergency stop"},
}

// writePlanError answers err: an input error with its code, a refusal
// with its status, anything else as an internal error (logged, not
// shown).
func writePlanError(w http.ResponseWriter, r *http.Request, op string, err error) {
	var de *changeplan.DecisionError
	var ce *changeplan.CapError
	var ip *changeplan.InvalidPlanError
	switch {
	case errors.As(err, &de):
		denyCode(w, de.Detail, de.Code, http.StatusBadRequest)
		return
	case errors.As(err, &ce):
		denyCode(w, ce.Error(), "over_cap", http.StatusConflict)
		return
	case errors.As(err, &ip):
		denyCode(w, ip.Error(), "invalid_plan", http.StatusConflict)
		return
	}
	for _, ref := range planRefusals {
		if errors.Is(err, ref.err) {
			denyCode(w, ref.msg, ref.code, ref.status)
			return
		}
	}
	internalError(w, r, op, err)
}
