package mcp

import (
	"context"
	"encoding/json"
	"errors"
)

// Resolve only after database binding, and never accept two sources of identity.
func (s *Server) resolveReport(ctx context.Context, raw json.RawMessage) (json.RawMessage, *rpcError) {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return nil, invalid("Provide a source fix.")
	}
	id, hasIssue := args["issue_id"]
	if !hasIssue {
		return raw, nil
	}
	var key string
	if _, duplicate := args["finding_id"]; duplicate || json.Unmarshal(id, &key) != nil ||
		!boundedText(key, 1, 2048) {
		return nil, invalid("Choose one issue from list_issues.")
	}
	db, bound := DatabaseFromContext(ctx)
	p, ok := PrincipalFromContext(ctx)
	if !bound || !ok || db == "" || db == "all" || !p.MayUseDatabase(db) ||
		(p.WritableDatabases != nil && !p.WritableDatabases[db]) {
		return nil, failure(codeNotPermitted, "Choose an allowed database.")
	}
	if s.core == nil {
		return nil, unconfigured("Issue lookups are unavailable.")
	}
	out, err := s.core(ctx, CoreRead{Database: db, Databases: []string{db},
		Operation: "source_finding", IssueID: key})
	if err != nil && !errors.Is(err, ErrIssueMissing) {
		return nil, failure(codeUnavailable, "Could not read this issue.")
	}
	n, ok := out.(int64)
	if err != nil || !ok || n <= 0 {
		return nil, failure(codeNotFound, "Choose an issue from list_issues.")
	}
	delete(args, "issue_id")
	args["finding_id"], _ = json.Marshal(n)
	normalized, err := json.Marshal(args)
	if err != nil {
		return nil, invalid("Invalid report.")
	}
	return normalized, nil
}
