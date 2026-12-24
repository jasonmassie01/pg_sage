package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentask"
	"github.com/pg-sage/sidecar/internal/agenttools"
)

type ChangeHandler func(context.Context, agentask.Submission) (agentask.Answer, error)

func (s *Server) WithChangeHandler(h ChangeHandler) *Server {
	s.change = h
	return s
}

func typedAsk(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && fields["change"] != nil
}

func (s *Server) submitAsk(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Database string          `json:"database"`
		ID       *int64          `json:"database_id"`
		Change   json.RawMessage `json:"change"`
		Reason   string          `json:"reason"`
	}
	var fields map[string]json.RawMessage
	if !decodeStrict(raw, &args) || json.Unmarshal(args.Change, &fields) != nil {
		return nil, invalid("Give one change and a reason.")
	}
	if id := fields["issue_id"]; len(id) > 0 && id[0] != '"' {
		n, err := strconv.ParseInt(string(id), 10, 64)
		if err != nil || n <= 0 {
			return nil, invalid("Give a positive issue ID.")
		}
		fields["issue_id"], _ = json.Marshal(string(id))
	}
	if hours := fields["hours"]; string(hours) == "0" || string(hours) == "null" {
		return nil, invalid("Choose 1 to 2160 hours.")
	}
	change, _ := json.Marshal(fields)
	var a agentask.Ask
	if !decodeStrict(change, &a) {
		return nil, invalid("Use only the fields for one kind of change.")
	}
	if err := a.Validate(args.Reason); err != nil {
		return nil, invalid(err.Error())
	}
	p, ok := PrincipalFromContext(ctx)
	if !ok || !p.MayUseDatabase(args.Database) || args.Database == "" || args.Database == "all" {
		return nil, failure(codeNotPermitted, "Choose a database from list_databases.")
	}
	if s.change == nil {
		return nil, unconfigured("Change requests are unavailable.")
	}
	req := agentask.Submission{Ask: a, Reason: args.Reason, Actor: ActorFromContext(ctx),
		Database: args.Database, DatabaseID: args.ID, Principal: p.PrincipalID, Name: p.Name}
	req.Other = s.otherAsk
	out, err := s.change(ctx, req)
	if errors.Is(err, agentask.ErrInvalid) {
		return nil, invalid(err.Error())
	}
	if err != nil {
		return nil, failure(codeUnavailable, "Cannot confirm the request. Check its status.")
	}
	return out, nil
}

func (s *Server) otherAsk(ctx context.Context, sub agentask.Submission) (agentask.Answer, error) {
	a := sub.Ask
	if a.Kind == "read_rows" {
		return s.accessAsk(ctx, sub)
	}
	backend, ok := s.backend.(AgentToolBackend)
	if !ok {
		return agentask.Answer{}, ErrProductionDependencyUnavailable
	}
	mark := "owned"
	if a.Because == "leave_alone" {
		mark = "exempt"
	}
	result, err := backend.MarkObject(ctx, agenttools.MarkRequest{Kind: "table", Subject: a.Object,
		Mark: mark, Evidence: sub.Reason}, sub.Actor)
	if err != nil {
		return agentask.Answer{}, err
	}
	answer := agentask.Answer{Verdict: "ask", State: "waiting", Text: "A person must confirm this note.",
		Reason: "approval_required", Title: result.Summary, Fix: "Use get_request_status for the answer.",
		Handle: "fact:" + strconv.FormatInt(result.FactID, 10)}
	if result.Status != "proposed" {
		answer.State, answer.Handle, answer.Verdict = "", "", "tell"
		answer.Text = "This note already has a decision."
		answer.Fix = "Read the existing note before asking again."
	}
	return answer, nil
}

func (s *Server) accessAsk(ctx context.Context, sub agentask.Submission) (agentask.Answer, error) {
	backend, ok := s.backend.(GrantToolBackend)
	if !ok {
		return agentask.Answer{}, ErrProductionDependencyUnavailable
	}
	if sub.Principal == "" {
		return agentask.Answer{Verdict: "refuse", Text: "This key has no agent login.",
			Reason: "agent_required", Fix: "Connect an agent before requesting rows."}, nil
	}
	hours := sub.Ask.Hours
	if hours == 0 {
		hours = 8
	}
	req := CapabilityRequest{Database: sub.Database, Reason: sub.Reason, Capability: "read",
		DurationMinutes: hours * 60}
	for _, t := range sub.Ask.Tables {
		req.Objects = append(req.Objects, CapabilityObject{Object: t.Table, Columns: t.Columns})
	}
	res, err := backend.RequestCapability(ctx, sub.Principal, req)
	if err != nil {
		return agentask.Answer{}, err
	}
	a := agentask.Answer{Verdict: "refuse", Reason: res.ReasonCode, Text: res.Detail, Fix: res.Fix}
	if a.Reason == "" {
		a.Reason = "access_restricted"
	}
	if a.Text == "" {
		a.Text = "Row access is restricted."
	}
	if a.Fix == "" {
		a.Fix = "Check the agent login and its database permissions."
	}
	if res.Verdict == VerdictObserveOnly {
		a.Verdict = "tell"
	}
	if res.Verdict == VerdictQueueApproval && res.RequestID > 0 {
		a.Verdict, a.State, a.Reason = "ask", "waiting", "approval_required"
		a.Text, a.Fix = "A person must review this access.", "Use get_request_status for the answer."
		a.Handle = "agent_request:" + strconv.FormatInt(res.RequestID, 10)
		a.DecideURL = res.ApprovalURL
	}
	return a, nil
}

func coreStatus(out map[string]any) {
	content, ok := out["structuredContent"].(map[string]any)
	if !ok || out["isError"] == true {
		return
	}
	content["text"] = content["outcome"]
	content["result"] = content["action_outcome"]
	content["decided_by"] = content["decided_by_kind"]
	switch content["state"] {
	case "pending":
		content["state"] = "waiting"
	case "verified", "completed":
		content["state"] = "done"
	case "approved":
		content["state"] = "scheduled"
	case "executed":
		content["state"] = "checking"
	}
	if next, ok := content["next"].(map[string]any); ok && next["tool"] == toolWaitForDecision {
		next["tool"] = toolGetRequestStatus
	}
}

func shortHandle(value string) string {
	if len(value) < 2 || !strings.Contains("crf", value[:1]) {
		return value
	}
	kind := map[byte]string{'c': "change_approval", 'r': "agent_request", 'f': "fact"}
	if _, err := strconv.ParseUint(value[1:], 10, 63); err == nil {
		return kind[value[0]] + ":" + value[1:]
	}
	return value
}
