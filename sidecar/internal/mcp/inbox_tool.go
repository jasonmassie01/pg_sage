package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/pg-sage/sidecar/internal/inbox"
)

// get_inbox (ux-01a) is the inbox for a supervisor that is itself an
// agent: the same payload as GET /api/v1/inbox, read-only. It never
// approves anything and an agent decides nothing from it (plan-03b): every
// item is actionable=false and is decided by a person on its own page.

const toolGetInbox = "get_inbox"

// databaseOptionalTools take the standard database argument but, without
// one, read every database the caller may read instead of requiring one.
// A named database is bound and checked like any other tool's.
var databaseOptionalTools = map[string]bool{"get_status": true, "list_issues": true, toolGetInbox: true, toolGetOutcomes: true,
	toolRestoreDrills: true}

// InboxRequest are get_inbox's typed arguments plus the databases the
// caller may see (nil: all).
type InboxRequest struct {
	Database  string   `json:"database,omitempty"`
	Kinds     []string `json:"kinds,omitempty"`
	Limit     int      `json:"limit,omitempty"`
	Attention bool     `json:"attention,omitempty"`
	Databases []string `json:"-"`
}

// InboxBackend serves get_inbox.
type InboxBackend interface {
	Inbox(context.Context, InboxRequest) (any, error)
}

// ErrInboxDatabaseNotFound is a get_inbox database that does not exist or
// that the caller may not read: one answer for both.
var ErrInboxDatabaseNotFound = errors.New("database not found")

func inboxTools() []Tool {
	kinds := make([]string, 0, 7)
	for _, k := range inbox.Kinds() {
		kinds = append(kinds, fmt.Sprintf("%q", k))
	}
	return []Tool{{Name: toolGetInbox,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"attention":{"type":"boolean","description":"include unsettled executions and ` +
			`Senior DBA work in monitored advice (default false)"},` +
			`"kinds":{"type":"array","items":{"type":"string","enum":[` +
			strings.Join(kinds, ",") + `]},"description":"kinds to list (default all)"},` +
			`"limit":{"type":"integer","minimum":1,"maximum":10000,` +
			`"description":"items returned (default 500); counts cover every item"}},` +
			`"additionalProperties":false}`)}}
}

func (s *Server) callInboxTool(ctx context.Context, _ string,
	raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Database  string   `json:"database"`
		Kinds     []string `json:"kinds"`
		Limit     *int     `json:"limit"`
		Attention bool     `json:"attention"`
	}
	if !decodeStrict(raw, &args) || args.Limit != nil &&
		(*args.Limit < 1 || *args.Limit > inbox.MaxLimit) {
		return nil, failure(codeInvalidParams, "invalid arguments: get_inbox takes only "+
			"database, kinds, limit (an integer from 1 to 10000) and attention (a boolean)")
	}
	req := InboxRequest{Database: args.Database, Kinds: args.Kinds, Attention: args.Attention}
	if args.Limit != nil {
		req.Limit = *args.Limit
	}
	if _, err := inbox.KindsOf(req.Kinds); err != nil {
		return nil, failure(codeInvalidParams, "invalid arguments: "+err.Error())
	}
	if req.Database != "" && validateTargetDatabase(req.Database) != nil {
		return nil, failure(codeInvalidParams, "invalid arguments: invalid database name")
	}
	if p, bound := PrincipalFromContext(ctx); bound && p.Databases != nil {
		req.Databases = append([]string{}, p.Databases...)
	}
	backend, ok := s.backend.(InboxBackend)
	if !ok {
		return nil, failure(codeInternal, "inbox unavailable")
	}
	result, err := backend.Inbox(ctx, req)
	if errors.Is(err, ErrInboxDatabaseNotFound) {
		return nil, failure(codeNotFound, "database not found")
	}
	if req.Attention && errors.Is(err, ErrProductionDependencyUnavailable) {
		return nil, failure(codeUnavailable, "The inbox is unavailable. "+
			"Recheck get_inbox on the same database before ruling out pending work.")
	}
	return toolResult(result, err)
}
