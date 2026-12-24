package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// get_request_status and wait_for_decision (mcp-01b) take the handle a
// held result carries ("<kind>:<id>", held_result.go) and report the item's
// state: {handle, database, state, decided_by_kind, outcome, next}. The
// status is the requester's own: another principal's handle, or a caller
// with no principal, gets not_found, the same answer as a handle that does
// not exist. Both tools only read; neither decides anything.

const (
	toolGetRequestStatus = "get_request_status"
	toolWaitForDecision  = "wait_for_decision"
)

var requestStatusToolNames = map[string]bool{toolGetRequestStatus: true,
	toolWaitForDecision: true}

// Handle kinds: the inbox kinds a held result names, plus a ledger
// decision the policy check withheld ("change:<evidence_id>").
var handleKinds = map[string]bool{"change_approval": true, "plan": true,
	"agent_request": true, "fact": true, "policy_exception": true, "change": true}

// evidenceIDPattern bounds a ledger evidence id in a change handle.
var evidenceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// RequestQuery names one held item on one database.
type RequestQuery struct {
	Database string
	Kind     string
	ID       string
}

// RequestRecord is a held item's state as its store has it now. Final
// says nothing more will happen to it; the owner fields say who made the
// request (an agent principal id, or the MCP actor that proposed it).
type RequestRecord struct {
	State            string
	DecidedByKind    string // "", person, policy or system
	Outcome          string
	Final            bool
	OwnerPrincipalID string
	OwnerActor       string
	Recovery         *changeplan.Recovery
	ActionID         string
	ActionOutcome    string
	MultipleActions  bool
	stages           *completedStages
}

// RequestStatusBackend reads a held item's state.
type RequestStatusBackend interface {
	RequestStatus(context.Context, RequestQuery) (RequestRecord, error)
}

// ErrRequestNotFound is a handle with no item behind it.
var ErrRequestNotFound = errors.New("request not found")

func requestStatusTools() []Tool {
	handle := `"handle":{"type":"string","maxLength":160,` +
		`"pattern":"^(change_approval|plan|agent_request|policy_exception|change):[^\\s]+$",` +
		`"description":"the handle a held result returned, such as change_approval:12"}`
	return []Tool{
		{Name: toolGetRequestStatus, InputSchema: json.RawMessage(`{"type":"object",` +
			`"properties":{` + handle + `},"required":["handle"],` +
			`"additionalProperties":false}`)},
		{Name: toolWaitForDecision, InputSchema: json.RawMessage(`{"type":"object",` +
			`"properties":{` + handle + `,"timeout_seconds":{"type":"integer",` +
			`"minimum":1,"maximum":60,"description":"how long to wait (default 30)"}},` +
			`"required":["handle"],"additionalProperties":false}`)},
	}
}

// statusArgs are the typed arguments of both tools.
type statusArgs struct {
	Database string          `json:"database"`
	Handle   json.RawMessage `json:"handle"`
	Timeout  json.RawMessage `json:"timeout_seconds"`
	Wait     json.RawMessage `json:"wait_seconds"`
}

// parseHandle reads "<kind>:<id>": a known kind, a positive int64 id, or
// an evidence id for a change.
func parseHandle(raw json.RawMessage) (string, string, bool) {
	var handle string
	if json.Unmarshal(raw, &handle) != nil {
		return "", "", false
	}
	kind, id, ok := strings.Cut(shortHandle(handle), ":")
	if !ok || !handleKinds[kind] {
		return "", "", false
	}
	if kind == "change" {
		return kind, id, evidenceIDPattern.MatchString(id)
	}
	n, err := strconv.ParseInt(id, 10, 64)
	return kind, id, err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

func invalidHandle(tool string) *rpcError {
	return failure(codeInvalidParams, "invalid arguments: "+tool+" takes a handle "+
		"\"<kind>:<id>\" (kind change_approval, plan, agent_request, policy_exception "+
		"or change) as a held result returned it")
}

func (s *Server) callRequestStatusTool(ctx context.Context, name string,
	raw json.RawMessage) (any, *rpcError) {
	var args statusArgs
	if !decodeStrict(raw, &args) {
		return nil, invalidHandle(name)
	}
	kind, id, ok := parseHandle(args.Handle)
	if !ok {
		return nil, invalidHandle(name)
	}
	query := RequestQuery{Database: args.Database, Kind: kind, ID: id}
	if len(args.Wait) > 0 {
		if name != toolGetRequestStatus || len(args.Timeout) > 0 {
			return nil, invalid("Give only wait_seconds with get_request_status.")
		}
		if string(args.Wait) != "0" {
			timeout, valid := waitTimeout(args.Wait)
			if !valid {
				return nil, invalid("Choose a wait of 0 to 60 whole seconds.")
			}
			return s.waitForDecision(ctx, query, timeout)
		}
	}
	if name == toolWaitForDecision {
		timeout, ok := waitTimeout(args.Timeout)
		if !ok {
			return nil, failure(codeInvalidParams, "invalid arguments: "+
				"timeout_seconds is a whole number from 1 to 60")
		}
		return s.waitForDecision(ctx, query, timeout)
	}
	record, failed := s.ownedStatus(ctx, query)
	if failed != nil {
		return nil, failed
	}
	return statusResult(query, record), nil
}

// ownedStatus reads the item and hides it from anyone but its requester.
func (s *Server) ownedStatus(ctx context.Context, q RequestQuery) (RequestRecord,
	*rpcError) {
	backend, ok := s.backend.(RequestStatusBackend)
	if !ok {
		return RequestRecord{}, failure(codeUnavailable,
			recheckStatus(q, "Could not read request status"))
	}
	record, err := backend.RequestStatus(ctx, q)
	switch {
	case errors.Is(err, ErrRequestNotFound):
		return RequestRecord{}, notFoundHandle(q)
	case err != nil:
		return RequestRecord{}, failure(codeUnavailable,
			recheckStatus(q, "Could not read request status"))
	case !ownsRequest(ctx, record):
		return RequestRecord{}, notFoundHandle(q)
	}
	return record, nil
}

// The retry is a read. A failed read is never permission to repeat a change.
func recheckStatus(q RequestQuery, reason string) string {
	target := handleOf(q)
	if q.Database != "" {
		target += " on " + printableName(q.Database)
	}
	msg := reason + ". Call get_request_status for " + target + "."
	switch q.Kind {
	case "change", "change_approval", "plan":
		msg += " Ask an operator to check action history and live database state " +
			"before retrying a change or resuming a plan."
	}
	return msg
}

func notFoundHandle(q RequestQuery) *rpcError {
	return failure(codeNotFound, "request "+handleOf(q)+" not found")
}

func handleOf(q RequestQuery) string { return q.Kind + ":" + q.ID }

// ownsRequest: the bound principal made the request. It fails closed: an
// unbound caller, or an item that names no owner, matches nobody.
func ownsRequest(ctx context.Context, record RequestRecord) bool {
	p, bound := PrincipalFromContext(ctx)
	if !bound {
		return false
	}
	// A recorded principal takes precedence over an older, reusable actor label.
	if record.OwnerPrincipalID != "" {
		return record.OwnerPrincipalID == strings.TrimSpace(p.PrincipalID)
	}
	actor := strings.TrimSpace(p.Actor)
	return actor != "" && record.OwnerActor != "" && record.OwnerActor == "mcp:"+actor
}

// actorOwnedKinds are the handle kinds whose store records the proposing
// actor as well as the principal (sage.plan created_by, sage.policy
// proposed_by); the others record only an agent principal id.
var actorOwnedKinds = map[string]bool{"plan": true, "policy_exception": true}

// canTrack: ownsRequest can match ctx's caller to the item handle names,
// so a held result may point it at get_request_status and
// wait_for_decision. A person over MCP whose change records no principal
// is never pointed at a status that can only answer not_found.
func canTrack(ctx context.Context, handle string) bool {
	p, bound := PrincipalFromContext(ctx)
	if !bound {
		return false
	}
	if strings.TrimSpace(p.PrincipalID) != "" {
		return true
	}
	kind, _, _ := strings.Cut(handle, ":")
	return actorOwnedKinds[kind] && strings.TrimSpace(p.Actor) != ""
}

// statusResult is the answer both tools give for record.
func statusResult(q RequestQuery, record RequestRecord) map[string]any {
	args := map[string]any{"handle": handleOf(q)}
	if q.Database != "" {
		args["database"] = q.Database
	}
	content := map[string]any{"handle": handleOf(q), "database": q.Database,
		"state": record.State, "decided_by_kind": record.DecidedByKind,
		"outcome": record.Outcome, "next": nil}
	if record.ActionID != "" {
		content["action_id"], content["action_outcome"] = record.ActionID, record.ActionOutcome
		content["href"] = page("actions", "action", record.ActionID, "database", q.Database)
	}
	switch {
	case record.MultipleActions:
		content["next"] = map[string]any{"tool": toolGetOutcomes,
			"arguments": map[string]any{"database": q.Database, "evidence": q.ID}}
	case record.stages != nil && q.Kind == "plan":
		content["stages"] = record.stages
		if len(record.stages.skips) != 0 {
			content["skipped_stages"] = record.stages.skips
		}
		inspect := databaseArgs(q.Database)
		inspect["plan_id"] = json.Number(q.ID)
		content["inspect"] = map[string]any{"tool": "get_plan", "arguments": inspect}
		content["href"] = page("actions", "tab", "plans", "plan", q.ID, "database", q.Database)
	case record.Recovery != nil:
		content["recovery"] = record.Recovery
		content["href"] = page("actions", "tab", "plans", "plan", q.ID, "database", q.Database)
		content["next"] = map[string]any{"tool": toolGetInbox,
			"arguments": inboxStatus(q.Database, "plan_approval")}
	case record.State == stateUnknown:
		content["next"] = map[string]any{"tool": toolGetRequestStatus, "arguments": args}
	case !record.Final:
		content["next"] = map[string]any{"tool": toolWaitForDecision, "arguments": args}
	}
	return toolSuccess(content)
}
