package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// An approval is a single decision. A redirect must never replay that
// decision. After acceptance, only reads of the reviewed change are allowed.
func (s *cliSession) submitApproval(ctx context.Context,
	path, database, hash string) (apiAnswer, error) {
	client := *s.api.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	api := *s.api
	api.http = &client
	query := dbQuery(database)
	query.Set("wait", "1")
	return api.send(ctx, http.MethodPost, path+"/approve", query, map[string]any{"card_hash": hash})
}

// Decode identifiers without rounding JSON integers through float64.
func matchesChange(ans apiAnswer, id int64, database string) bool {
	var got struct {
		ID       int64  `json:"id"`
		QueueID  int64  `json:"queue_id"`
		Database string `json:"database"`
	}
	return json.Unmarshal(ans.raw, &got) == nil && got.ID == id && got.QueueID == id &&
		got.Database == database
}

func (s *cliSession) followApproval(ctx context.Context, received apiAnswer,
	id int64, database string) (apiAnswer, error) {
	path := fmt.Sprintf("/api/v1/changes/%d", id)
	query := dbQuery(database)
	if !matchesChange(received, id, database) || received.body["ok"] != true ||
		received.body["execution_started"] != true || received.body["status"] != "executing" ||
		received.body["executed"] == true {
		return apiAnswer{}, errors.New("could not confirm the approval receipt")
	}
	_, _ = fmt.Fprintf(s.human, "change %d on %s: Working. Checking progress at %s?%s\n",
		id, database, path, query.Encode())
	for {
		ans, err := s.api.send(ctx, http.MethodGet, path, query, nil)
		if err != nil {
			return apiAnswer{}, err
		}
		if ans.status != http.StatusOK || !matchesChange(ans, id, database) {
			return apiAnswer{}, errors.New("could not confirm the change number and database")
		}
		switch ans.body["status"] {
		case "approved", "pending", "executing":
			if ans.body["executed"] == true {
				return apiAnswer{}, errors.New("conflicting progress and completion states")
			}
		case "executed", "failed", "indeterminate", "executed_but_unrecorded", "scheduled",
			"cancelled", "expired", "rejected", "superseded":
			return ans, nil
		default:
			return apiAnswer{}, errors.New("unrecognized change status")
		}
		select {
		case <-ctx.Done():
			return apiAnswer{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *cliSession) unconfirmedApproval(id int64, database string, err error) int {
	_, _ = fmt.Fprintf(s.env.stderr, "Change %d on %s may still run. Check "+
		"GET /api/v1/changes/%d?%s before retrying.\n", id, database, id, dbQuery(database).Encode())
	return s.fail(err, planExitAuth)
}

func (s *cliSession) approvalResult(a decisionArgs, database string, ans apiAnswer) int {
	b := ans.body
	var message string
	code := planExitOK
	switch {
	case b["status"] == "scheduled":
		message = "approved for its maintenance window"
		if label, _ := b["run_after_label"].(string); label != "" {
			message += ", starting " + label
		}
	case b["status"] == "indeterminate":
		message = "the outcome is unknown. Inspect the execution attempt before retrying."
		code = planExitRefused
	case b["status"] == "executed_but_unrecorded":
		message = "the change ran, but its result was not recorded. Reconcile it before retrying."
		code = planExitRefused
	case b["executed"] == true && b["ok"] != false &&
		(b["status"] == "executed" || b["status"] == "approved" || b["status"] == nil):
		verification, _ := b["verification_status"].(string)
		if verification == "" {
			verification = "pending"
		}
		message = fmt.Sprintf("approved and run (verification %s", verification)
		if logID := b["action_log_id"]; logID != nil {
			message += fmt.Sprintf(", action log %v", logID)
		}
		message += ")"
	default:
		code = planExitRefused
		message, _ = b["error"].(string)
		if message == "" {
			message, _ = b["label"].(string)
		}
		if message == "" {
			message = "completion was not confirmed. Check Changes before retrying."
		}
	}
	if a.json {
		s.printJSON(ans.raw)
	} else {
		_, _ = fmt.Fprintf(s.env.stdout, "change %d on %s: %s\n", a.id, database, s.api.redact(message))
	}
	return code
}
