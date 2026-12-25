package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/chatops"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// Approval-card decisions from chat (roadmap 1.5). The callback is
// already signed by its provider, processed once per delivery, and
// attributed to a mapped operator or admin (callbackHandler). The card
// token must then name a card sent to this very channel that is unused
// and unexpired, and the queue item must still have the content the card
// showed. The token is consumed before the decision, so a card decides at
// most once; the decision goes through the UI's approval path. An Approve
// is checked for readiness first: one refused for any reason but the
// maintenance window keeps its token, and a window-only refusal schedules
// the approval for the next opening (policy-04).

// chatSnooze is how long a chat Snooze defers a card.
const chatSnooze = 4 * time.Hour

// chatopsNow is the clock a card's expiry is checked against.
var chatopsNow = time.Now

// cardOutcome is a card decision's response, chat reply and HTTP status.
type cardOutcome struct {
	body   map[string]any
	text   string
	status int
}

// decideCard applies one card decision.
func (d *chatopsDeps) decideCard(w http.ResponseWriter, r *http.Request, ch notify.Channel,
	a chatops.Action, user auth.User) {
	card, reg, current, ok := d.checkCard(w, r, ch, a)
	inst := reg.inst
	if !ok || !d.allowChatDatabase(w, r, ch, a, user, card.Database) {
		return
	}
	if a.Decision == chatops.DecisionSnooze && approvalcard.SignalsBackend(*current) {
		// A backend signal is decided now or not at all; the card stays usable.
		reply(ch, a, "Not snoozed: a backend signal cannot be snoozed. Approve or reject it.")
		denyCode(w, "a backend signal cannot be snoozed", "snooze_unavailable",
			http.StatusConflict)
		return
	}
	if a.Decision == chatops.DecisionApprove && approvalRefusedBeforeConsume(w, r, ch, a, inst,
		*current) {
		return
	}
	if _, err := d.cards.Consume(r.Context(), a.CardToken, user.ID, a.Decision,
		a.MessageID); err != nil {
		writeCardError(w, r, err)
		return
	}
	as := store.NewActionStore(inst.Pool)
	if ch.QuietTZ == "" {
		ch.QuietTZ = installTimezone(d.mgr)
	}
	var out cardOutcome
	switch a.Decision {
	case chatops.DecisionApprove:
		out = approveCardFromChat(r, as, inst, card, current, user)
	case chatops.DecisionSnooze:
		out = snoozeCardFromChat(r, as, card, a, user, ch)
	default:
		out = d.rejectCardFromChat(r, reg, card, current, a, user, ch)
	}
	if a.Decision == chatops.DecisionApprove || out.body["status"] == "rejected" {
		syncSREProposal(r.Context(), inst, current)
	}
	out.body["database"], out.body["queue_id"] = inst.Name, card.QueueID
	reply(ch, a, out.text)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(out.status)
	if err := json.NewEncoder(w).Encode(out.body); err != nil {
		slog.Warn("chat card response not written", "queue_id", card.QueueID, "error", err)
	}
}

// checkCard verifies the card a token names: issued to this channel,
// unused, unexpired, and unchanged since it was sent; an Approve must also
// be within the chat approval cap (ux-09a, D7), whatever else changed.
func (d *chatopsDeps) checkCard(w http.ResponseWriter, r *http.Request, ch notify.Channel,
	a chatops.Action) (chatops.CardDelivery, cardRegistration, *store.QueuedAction,
	bool) {
	card, err := d.cards.Lookup(r.Context(), a.CardToken)
	switch {
	case err != nil:
		writeCardError(w, r, err)
		return card, cardRegistration{}, nil, false
	case card.ChannelID != ch.ID:
		slog.Warn("approval card used from another channel", "card", card.ID,
			"issued_to", card.ChannelID, "used_from", ch.ID)
		denyCode(w, "this card was sent to another channel", "wrong_channel",
			http.StatusForbidden)
		return card, cardRegistration{}, nil, false
	case card.UsedAt != nil:
		writeCardError(w, r, chatops.ErrCardUsed)
		return card, cardRegistration{}, nil, false
	case card.Expired(chatopsNow()):
		writeCardError(w, r, chatops.ErrCardExpired)
		return card, cardRegistration{}, nil, false
	}
	reg, current, ok := d.cardItem(w, r, card)
	if !ok {
		return card, cardRegistration{}, nil, false
	}
	if a.Decision == chatops.DecisionApprove && d.refuseAboveChatCap(w, ch, a, *current) {
		return card, cardRegistration{}, nil, false
	}
	hash, err := approvalcard.CurrentHash(r.Context(), reg.inst.Pool, *current)
	if err != nil {
		internalError(w, r, "approval card hash", err)
		return card, cardRegistration{}, nil, false
	}
	if hash != card.CardHash || !reg.current(d.mgr) {
		slog.Warn("approval card refused: content changed after it was sent",
			"queue_id", card.QueueID, "card", card.ID)
		reply(ch, a, "Refused: this action changed after the card was sent. "+
			"Review the current version in pg_sage.")
		denyCode(w, "the action changed after this card was sent", "content_changed",
			http.StatusConflict)
		return card, cardRegistration{}, nil, false
	}
	return card, reg, current, true
}

// cardItem loads the monitored database and queue item a card names.
func (d *chatopsDeps) cardItem(w http.ResponseWriter, r *http.Request,
	card chatops.CardDelivery) (cardRegistration, *store.QueuedAction, bool) {
	inst := d.mgr.GetInstance(card.Database)
	if inst == nil || inst.Pool == nil || inst.Executor == nil {
		denyCode(w, "the card's database is not monitored", "not_found",
			http.StatusNotFound)
		return cardRegistration{}, nil, false
	}
	reg := bindCardRegistration(inst)
	current, err := store.NewActionStore(inst.Pool).GetByID(r.Context(), card.QueueID)
	if err != nil {
		denyCode(w, "the card's action no longer exists", "not_found",
			http.StatusNotFound)
		return cardRegistration{}, nil, false
	}
	return reg, current, true
}

func writeCardError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, chatops.ErrCardUnknown):
		denyCode(w, "unknown approval card", "unknown_card", http.StatusNotFound)
	case errors.Is(err, chatops.ErrCardUsed):
		denyCode(w, "this card was already used", "card_used", http.StatusConflict)
	case errors.Is(err, chatops.ErrCardExpired):
		denyCode(w, "this card expired; open pg_sage to decide", "card_expired",
			http.StatusGone)
	default:
		internalError(w, r, "approval card", err)
	}
}

// approveCardFromChat approves exactly the SQL the card showed.
func approveCardFromChat(r *http.Request, as *store.ActionStore,
	inst *fleet.DatabaseInstance, card chatops.CardDelivery, current *store.QueuedAction,
	user auth.User) cardOutcome {
	ctx := store.WithExpectedProposal(r.Context(), current.ProposalRef())
	body, refused := approveAndRunExpecting(ctx, as, inst.Executor, card.QueueID,
		user.ID, current.ProposedSQL)
	if refused != nil {
		msg := refused.msg
		status := http.StatusConflict
		if refused.approveErr != nil {
			msg = "the action is no longer awaiting approval"
		} else if refused.code != "" {
			status = refused.status
		}
		answer := map[string]any{"ok": false, "error": msg, "decision": "approve"}
		if refused.code != "" {
			answer["code"] = refused.code
		}
		return cardOutcome{body: answer,
			text: "Not approved: " + strings.TrimSuffix(msg, ".") + ".", status: status}
	}
	body["decision"] = "approve"
	return cardOutcome{body: body, status: http.StatusOK,
		text: cardApprovalText(user.Email, card.Title, inst.Name, body)}
}

// cardApprovalText is the chat reply to an approval the card's Approve made.
func cardApprovalText(approver, title, database string, body map[string]any) string {
	if progress := approvalProgressText(database, body); progress != "" {
		return fmt.Sprintf("Approved by %s. %s", approver, progress)
	}
	if body["status"] == "scheduled" {
		return fmt.Sprintf("Approved by %s. Scheduled for the window opening %v; cancel "+
			"in pg_sage.", approver, body["run_after_label"])
	}
	if text := unresolvedOutcomeText(body); text != "" {
		return fmt.Sprintf("Approved by %s, but %s", approver, text)
	}
	if body["code"] == "changed_meanwhile" {
		return fmt.Sprintf("Approved by %s. %v", approver, body["error"])
	}
	if body["executed"] != true {
		return fmt.Sprintf("Approved by %s, but the action did not run: %v", approver,
			body["error"])
	}
	return fmt.Sprintf("Approved by %s: %q ran on %s (verification: %v). The verified "+
		"result will follow here.", approver, title, database, body["verification_status"])
}

// rejectCardFromChat rejects the item; the rejection keeps this exact
// change behind approval (operator-rejection rule).
func (d *chatopsDeps) rejectCardFromChat(r *http.Request, reg cardRegistration,
	card chatops.CardDelivery, current *store.QueuedAction, a chatops.Action,
	user auth.User, ch notify.Channel) cardOutcome {
	reason := fmt.Sprintf("rejected in %s by %s", a.Provider, user.Email)
	review := approvalcard.Card{Database: card.Database, QueueID: card.QueueID,
		Reference: current.ProposalRef(), CardHash: card.CardHash,
		Status: current.Status, ProposedAt: current.ProposedAt}
	req := rejectionRequest{Reason: reason}
	if reg.inst != nil && reg.inst.Executor != nil && reg.inst.Executor.PermissionStore() != nil {
		req.Reason = "Not now via " + a.Provider
	}
	if err := reg.rejectWithAnswer(r.Context(), d.mgr, review, user.ID, &req); err != nil {
		status, msg := http.StatusConflict, "The request changed or is no longer pending."
		if !errors.Is(err, store.ErrNotPending) && !errors.Is(err, recommendation.ErrRevised) {
			status, msg = http.StatusInternalServerError, "Could not confirm the decision."
			slog.Warn("chat card reject failed", "queue_id", card.QueueID, "error", err)
		}
		return cardOutcome{body: map[string]any{"ok": false, "decision": "deny",
			"error": msg}, status: status, text: msg + " Check the current request in pg_sage."}
	}
	if req.Until != nil {
		return cardOutcome{body: map[string]any{"ok": true, "decision": "deny", "status": "rejected",
			"until": req.Until}, status: http.StatusOK, text: "Not now until " +
			chatTime(ch, *req.Until) + ". A new approval will be required."}
	}
	return cardOutcome{body: map[string]any{"ok": true, "decision": "deny",
		"status": "rejected"}, status: http.StatusOK, text: fmt.Sprintf(
		"Rejected by %s. pg_sage will not run this change without a new approval.",
		user.Email)}
}

// snoozeCardFromChat defers the item; pg_sage sends the card again when
// the snooze ends.
func snoozeCardFromChat(r *http.Request, as *store.ActionStore, card chatops.CardDelivery,
	a chatops.Action, user auth.User, ch notify.Channel) cardOutcome {
	reason := fmt.Sprintf("snoozed in %s by %s", a.Provider, user.Email)
	until, err := snoozeItem(r.Context(), as, card.QueueID, user.ID, chatSnooze, reason)
	if err != nil {
		slog.Warn("chat card snooze failed", "queue_id", card.QueueID, "error", err)
		return cardOutcome{body: map[string]any{"ok": false, "decision": "snooze",
			"error": "not awaiting approval"}, status: http.StatusConflict,
			text: "Not snoozed: the action is no longer awaiting approval."}
	}
	return cardOutcome{body: map[string]any{"ok": true, "decision": "snooze",
		"status": "snoozed", "snoozed_until": until}, status: http.StatusOK,
		text: fmt.Sprintf("Snoozed by %s until %s; pg_sage will ask again then.",
			user.Email, chatTime(ch, until))}
}

// refuseAboveChatCap refuses an Approve of a change above the chat
// approval cap (ux-09a, D7) before the token is consumed: nothing runs, the
// card still takes Reject, and the reply sends the person to pg_sage. It
// writes the refusal and reports true.
func (d *chatopsDeps) refuseAboveChatCap(w http.ResponseWriter, ch notify.Channel,
	a chatops.Action, current store.QueuedAction) bool {
	ok, reason := approvalcard.RemoteApprovalAllowed(approvalcard.ActionTier(current),
		d.chatCap)
	if ok {
		return false
	}
	slog.Info("chat approval refused above the chat approval cap", "queue_id", current.ID,
		"reason", reason)
	reply(ch, a, approvalcard.RemoteApprovalRefusal(reason, current.ID))
	denyCode(w, "approve this change in pg_sage: "+reason, "tier_cap",
		http.StatusForbidden)
	return true
}

// approvalRefusedBeforeConsume refuses an Approve the gate would refuse for
// any reason but the maintenance window, before the card token is used, so
// the card stays usable once the refusal clears. It writes the refusal and
// reports true; a ready or window-only approval goes on to Consume.
func approvalRefusedBeforeConsume(w http.ResponseWriter, r *http.Request, ch notify.Channel,
	a chatops.Action, inst *fleet.DatabaseInstance, current store.QueuedAction) bool {
	as := store.NewActionStore(inst.Pool)
	readiness, ok := approvalReadiness(r.Context(), as, inst.Executor, current)
	if ok || (readiness.PolicyKnown && readiness.Policy.WindowOnly) {
		return false
	}
	reason := strings.TrimSpace(readiness.DeferReason)
	if reason == "" {
		reason = "action is not eligible for approval"
	}
	reply(ch, a, "Not approved: "+reason+". The card stays usable.")
	denyCode(w, "action is not eligible: "+reason, "not_eligible", http.StatusConflict)
	return true
}
