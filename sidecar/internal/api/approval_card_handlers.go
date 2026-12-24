package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/inbox"
	"github.com/pg-sage/sidecar/internal/store"
)

// Approval cards (roadmap 1.5): every queued action as one card with the
// why, decided through the same approval path as the Actions page. An
// approval names the card hash it was shown; if the action changed since,
// it is refused.

// Snooze bounds.
const (
	maxSnoozeHours     = 168
	defaultSnoozeHours = 4
)

// approvalCardHandlers serve the cards of the fleet's databases, each with
// its class trust from the trust ledgers (nil: none). remoteCap is
// notification_policy.chat_approval_max_tier, which caps an approval made
// with an API token (the CLI) as it caps one made from chat (D7).
type approvalCardHandlers struct {
	mgr     *fleet.DatabaseManager
	live    *fleet.DatabaseManager // only to detect replacement of a member of a read view
	ledgers *earned.Registry
	// allower resolves a database's ledger for allow-always (ux-07a); nil
	// reads ledgers.
	allower   func(database string) (alwaysAllower, bool)
	remoteCap string
}

func registerApprovalCardRoutes(mux *http.ServeMux, mgr *fleet.DatabaseManager,
	ledgers *earned.Registry, remoteCap string) {
	h := &approvalCardHandlers{mgr: mgr, ledgers: ledgers, remoteCap: remoteCap}
	view := func(read func(*approvalCardHandlers, http.ResponseWriter, *http.Request)) func(
		*fleet.DatabaseManager) http.Handler {
		return func(m *fleet.DatabaseManager) http.Handler {
			v := &approvalCardHandlers{mgr: m, live: mgr, ledgers: ledgers}
			return cardScope(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				read(v, w, r)
			}))
		}
	}
	routeAggregate(mux, "GET /api/v1/approvals", gateOperator, mgr,
		view((*approvalCardHandlers).list))
	routeAggregate(mux, "GET /api/v1/approvals/{id}", gateOperator, mgr,
		view((*approvalCardHandlers).get))
	routeAggregate(mux, "GET /api/v1/changes/{id}", gateOperator, mgr,
		view((*approvalCardHandlers).change))
	card := approvalCardDatabase(mgr)
	routeDB(mux, "POST /api/v1/approvals/{id}/approve", gateOperator, card,
		cardScope(timeDecision(inbox.KindChangeApproval, actionWaitingSince(fleetActions(mgr)),
			http.HandlerFunc(h.approve))))
	routeDB(mux, "POST /api/v1/approvals/{id}/reject", gateOperator, card,
		cardScope(http.HandlerFunc(h.reject)))
	routeDB(mux, "POST /api/v1/approvals/{id}/snooze", gateOperator, card,
		cardScope(http.HandlerFunc(h.snooze)))
	// It grants autonomy too, so it is an admin's, like a promotion (an
	// admin is never database-scoped; the handler resolves ?database=).
	route(mux, "POST /api/v1/approvals/{id}/approve-and-allow", gateAdmin,
		cardScope(http.HandlerFunc(h.approveAndAllow)))
	// One request, several databases: fleet-wide (apiauth-08), ux-07b.
	route(mux, "POST "+bulkApprovePath, gateOperator, cardScope(http.HandlerFunc(h.bulkApprove)))
}

// URL.Query silently drops malformed pairs. Reject them before reading a card or
// measuring a decision. A bulk request names its targets only on its body items.
func cardScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		db := q.Get("database")
		if err != nil || len(q["database"]) > 1 || (q.Has("database") &&
			(db == "" || validateDatabaseParam(db) != nil || r.URL.Path == bulkApprovePath)) {
			deny(w, "use a single valid database per approval", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// The authorized view selects every target. The live registry can only refuse
// an alias that changed while its card or readiness was being read.
func (h *approvalCardHandlers) current(w http.ResponseWriter, reg cardRegistration) bool {
	mgr := h.live
	if mgr == nil {
		mgr = h.mgr
	}
	if !reg.current(mgr) {
		denyCode(w, "database changed during review, refresh approvals", "content_changed",
			http.StatusConflict)
		return false
	}
	return true
}

// cardLoader reads one database's cards with its executor's trust level
// and its class trust from the ledgers.
func (h *approvalCardHandlers) cardLoader(ctx context.Context,
	inst *fleet.DatabaseInstance) approvalcard.Loader {
	l := approvalcard.Loader{Pool: inst.Pool, Database: inst.Name}
	if h.ledgers != nil {
		l.Trust = h.ledgers
	}
	if inst.Executor != nil {
		l.TrustLevel = inst.Executor.CurrentTrust(ctx)
		l.Waits = inst.Executor.VerificationWaits()
		if h.ledgers != nil {
			ceil := inst.Executor.AutonomyCeiling(ctx,
				inst.SnapshotStatus().Capabilities.IsReplica)
			l.Ceiling = &ceil
		}
	}
	return l
}

func (h *approvalCardHandlers) list(w http.ResponseWriter, r *http.Request) {
	db, ok := readDatabaseParam(w, r)
	if !ok || rejectUnknownDatabase(w, h.mgr, db) {
		return
	}
	cards := make([]approvalcard.Card, 0)
	var used []cardRegistration
	failures := make([]map[string]string, 0)
	for _, inst := range sortedFleetInstances(h.mgr) {
		if inst == nil || inst.Pool == nil || (db != "" && db != "all" && inst.Name != db) {
			continue
		}
		reg := bindCardRegistration(inst)
		used = append(used, reg)
		got, err := h.cardLoader(r.Context(), inst).Pending(r.Context())
		if err != nil {
			failures = append(failures, fleetReadFailure(inst.Name, "list approval cards", err))
			continue
		}
		for i := range got {
			got[i].CardHash = reg.reviewHash(got[i])
		}
		cards = append(cards, offerAllowAlways(r, got)...)
	}
	withApprovalPRNotes(r.Context(), cards) // cli-02b
	for _, reg := range used {
		if !h.current(w, reg) {
			return
		}
	}
	jsonResponse(w, map[string]any{"cards": cards, "total": len(cards), "errors": failures})
}

// cardTarget resolves {id} and ?database= (optional with one database).
func (h *approvalCardHandlers) cardTarget(w http.ResponseWriter,
	r *http.Request) (*fleet.DatabaseInstance, int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		denyCode(w, "invalid queue item id", "invalid_request", http.StatusBadRequest)
		return nil, 0, false
	}
	db, ok := readDatabaseParam(w, r)
	if !ok {
		return nil, 0, false
	}
	instances := sortedFleetInstances(h.mgr)
	if db == "" || db == "all" {
		if len(instances) != 1 {
			denyCode(w, "database is required", "invalid_request", http.StatusBadRequest)
			return nil, 0, false
		}
		db = instances[0].Name
	}
	inst := h.mgr.GetInstance(db)
	if inst == nil || inst.Pool == nil || inst.Executor == nil || !tokenMayUse(r, db) {
		denyCode(w, "database not found", "not_found", http.StatusNotFound)
		return nil, 0, false
	}
	return inst, id, true
}

// loadCard reads the card of a target, answering 404 when it is missing.
func (h *approvalCardHandlers) loadCard(w http.ResponseWriter, r *http.Request,
	reg cardRegistration, id int) (approvalcard.Card, bool) {
	c, err := h.cardLoader(r.Context(), reg.inst).Card(r.Context(), id)
	if !h.current(w, reg) {
		return c, false
	}
	switch {
	case errors.Is(err, approvalcard.ErrNotFound):
		denyCode(w, "queue item not found", "not_found", http.StatusNotFound)
		return c, false
	case err != nil:
		internalError(w, r, "approval card", err)
		return c, false
	}
	return c, true
}

func (h *approvalCardHandlers) get(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.cardTarget(w, r)
	if !ok {
		return
	}
	reg := bindCardRegistration(inst)
	c, ok := h.loadCard(w, r, reg, id)
	if !ok {
		return
	}
	as := store.NewActionStore(inst.Pool)
	a, err := as.GetByID(r.Context(), id)
	if !h.current(w, reg) {
		return
	}
	if err != nil || a == nil || a.Status != c.Status || a.ProposalRef() != c.Reference {
		if err == nil && a != nil && decisionSinceCardRead(c, *a) {
			denyCode(w, "the action is no longer awaiting approval", "not_pending", http.StatusConflict)
		} else {
			deny(w, "unable to confirm the current request, refresh approvals", http.StatusConflict)
		}
		return
	}
	body := map[string]any{"eligible": false}
	if a.Status == "pending" {
		addAnswerChoices(r.Context(), inst, id, body)
		readiness, _ := approvalReadiness(r.Context(), as, inst.Executor, *a)
		body["eligible"] = readiness.Eligible
		if readiness.Access != nil {
			body["access_guidance"] = readiness.Access
		}
		if readiness.DeferReason != "" {
			body["defer_reason"] = readiness.DeferReason
		}
		if !readiness.Eligible && readiness.PolicyKnown && readiness.Policy.WindowOnly {
			body["policy_detail"] = map[string]bool{"window_only": true}
		}
	}
	if a.Status == "scheduled" {
		body["schedule"] = cardSchedule(*a, time.Now())
	}
	c = offerAllowAlways(r, []approvalcard.Card{c})[0]
	c.ApprovalPR = approvalPRNote(r.Context(), inst.Name, c, a) // cli-02b
	c.CardHash = reg.reviewHash(c)
	body["card"] = c
	if h.current(w, reg) {
		jsonResponse(w, body)
	}
}

// A decision can land between the card and readiness reads. Only report
// not_pending for the same proposal. Its worker may have extended its
// expiry. This comparison can only explain a refusal, never authorize it.
func decisionSinceCardRead(c approvalcard.Card, a store.QueuedAction) bool {
	if c.Status != "pending" || !c.ProposedAt.Equal(a.ProposedAt) {
		return false
	}
	switch a.Status {
	case "approved", "executed", "failed", "indeterminate", "executed_but_unrecorded":
		if a.DecidedAt != nil && a.ExpiresAt.After(c.ExpiresAt) {
			a.ExpiresAt = c.ExpiresAt
		}
	case "rejected", "scheduled", "expired":
	// Decisions outside the worker keep the original proposal lifetime.
	default:
		return false
	}
	return a.ProposalRef() == c.Reference
}

// decodeCardBody reads a decision body; an empty body is invalid.
func decodeCardBody(w http.ResponseWriter, r *http.Request, out any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if err := dec.Decode(out); err != nil {
		denyCode(w, "invalid JSON body", "invalid_request", http.StatusBadRequest)
		return false
	}
	return true
}

// pendingCard loads the card of a pending item and checks the hash the
// caller saw (when one is required or given).
func (h *approvalCardHandlers) pendingCard(w http.ResponseWriter, r *http.Request,
	inst *fleet.DatabaseInstance, id int, seenHash string, required bool) (
	approvalcard.Card, bool) {
	if required && strings.TrimSpace(seenHash) == "" {
		denyCode(w, "card_hash is required", "invalid_request", http.StatusBadRequest)
		return approvalcard.Card{}, false
	}
	reg := bindCardRegistration(inst)
	c, ok := h.loadCard(w, r, reg, id)
	if !ok {
		return c, false
	}
	if c.Status != "pending" {
		denyCode(w, "the action is no longer awaiting approval ("+c.Status+")",
			"not_pending", http.StatusConflict)
		return c, false
	}
	if seenHash != "" && seenHash != reg.reviewHash(c) {
		denyCode(w, "the action changed after this card was shown; review it again",
			"content_changed", http.StatusConflict)
		return c, false
	}
	return c, true
}

func (h *approvalCardHandlers) approve(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.cardTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		CardHash string `json:"card_hash"`
	}
	if !decodeCardBody(w, r, &req) {
		return
	}
	c, ok := h.pendingCard(w, r, inst, id, req.CardHash, true)
	if !ok || !h.remoteApprovalAllowed(w, r, inst, id) {
		return
	}
	user := UserFromContext(r.Context())
	ctx, valid := approvalWait(w, r)
	if !valid {
		return
	}
	ctx = store.WithExpectedProposal(ctx, c.Reference)
	body, refused := approveAndRunExpecting(ctx, store.NewActionStore(inst.Pool),
		inst.Executor, id, user.ID, c.SQL)
	if refused != nil {
		refused.writeCode(w, id)
		return
	}
	body["database"] = inst.Name
	if body["execution_started"] == true {
		body["title"] = c.Title
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusAccepted)
	}
	jsonResponse(w, body)
}

func (h *approvalCardHandlers) reject(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.cardTarget(w, r)
	if !ok {
		return
	}
	var req rejectionRequest
	if !decodeRejection(w, r, &req) {
		return
	}
	if req.Answer != "" && (req.CardHash == nil || (req.Answer != "never" && req.Answer != "not_now")) {
		denyCode(w, "Review the current question first.", "invalid_request", http.StatusBadRequest)
		return
	}
	if req.Answer != "" && strings.TrimSpace(req.Reason) == "" {
		req.Reason = req.Answer
	}
	if req.Reason = strings.TrimSpace(req.Reason); req.Reason == "" {
		denyCode(w, "reason is required", "invalid_request", http.StatusBadRequest)
		return
	}
	// Only older callers that omit the field get the reason-only path.
	var seen string
	if req.CardHash != nil && (json.Unmarshal(req.CardHash, &seen) != nil ||
		strings.TrimSpace(seen) == "") {
		denyCode(w, "invalid card_hash", "invalid_request", http.StatusBadRequest)
		return
	}
	reg := bindCardRegistration(inst)
	c, ok := h.pendingCard(w, r, inst, id, seen, false)
	if !ok {
		return
	}
	user := UserFromContext(r.Context())
	if err := reg.rejectWithAnswer(r.Context(), h.mgr, c, user.ID, &req); err != nil {
		rejectionError(w, r, err)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "queue_id": id, "database": inst.Name,
		"status": "rejected", "answer": req.Answer, "until": req.Until})
}

func (h *approvalCardHandlers) snooze(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.cardTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Hours  json.Number `json:"hours"`
		Reason string      `json:"reason"`
	}
	if !decodeCardBody(w, r, &req) {
		return
	}
	hours, err := req.Hours.Int64()
	if req.Hours == "" {
		hours, err = defaultSnoozeHours, nil
	}
	if err != nil || hours < 1 || hours > maxSnoozeHours {
		denyCode(w, "hours must be a whole number from 1 to 168", "invalid_request",
			http.StatusBadRequest)
		return
	}
	user := UserFromContext(r.Context())
	if inst.Executor != nil && inst.Executor.PermissionStore() != nil {
		key, err := answerTarget(r.Context(), inst, id)
		if err != nil {
			internalError(w, r, "confirming question urgency", err)
			return
		}
		hours = min(hours, int64(key.Hours()))
	}
	until, err := snoozeItem(r.Context(), store.NewActionStore(inst.Pool), id, user.ID,
		time.Duration(hours)*time.Hour, req.Reason)
	if err != nil {
		denyCode(w, "the action is no longer awaiting approval", "not_pending",
			http.StatusConflict)
		return
	}
	jsonResponse(w, map[string]any{"ok": true, "queue_id": id, "database": inst.Name,
		"status": "snoozed", "snoozed_until": until})
}

// snoozeItem snoozes a pending item for d with a reason (a default one
// when none is given).
func snoozeItem(ctx context.Context, as *store.ActionStore, id, userID int,
	d time.Duration, reason string) (time.Time, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "snoozed for " + d.String()
	}
	until := time.Now().Add(d).UTC()
	return until, as.Snooze(ctx, id, userID, until, reason)
}

// writeCode answers a refused card approval with a stable error code.
func (r *approvalRefusal) writeCode(w http.ResponseWriter, queueID int) {
	switch {
	case r.approveErr != nil:
		slog.Warn("approval card refused", "queue_id", queueID, "error", r.approveErr)
		denyCode(w, "the action is no longer awaiting approval, or it changed",
			"not_pending", http.StatusConflict)
	case r.status == http.StatusNotFound:
		denyCode(w, "queue item not found", "not_found", http.StatusNotFound)
	case r.code != "":
		denyCode(w, r.msg, r.code, r.status)
	default:
		denyCode(w, r.msg, "not_eligible", r.status)
	}
}
