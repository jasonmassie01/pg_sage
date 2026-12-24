package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/sqlast"
)

// A key selects tools independently of authorization. A session and a local
// client without a key retain the original registry.
func toolsetFor(name string) string {
	switch name {
	case "list_databases", "get_status", "list_issues", "get_issue", "top_queries",
		"explain_query", "whatif_index", "lint_migration", "request_change", "get_request_status",
		"report_source_fix", "agent_query":
		return "core"
	case "ask_sage":
		return "ask"
	}
	if strings.HasPrefix(name, "sre_") || strings.HasPrefix(name, "specialist_") {
		return "incidents"
	}
	return "dba"
}

func hasToolset(p Principal, name string) bool {
	return p.Toolsets == nil || slices.Contains(p.Toolsets, toolsetFor(name))
}

func (s *Server) rowDatabases(ctx context.Context, p Principal) []string {
	if !sqlast.Available() || p.Kind != KindAgent || p.PrincipalID == "" {
		return nil
	}
	backend, ok := s.backend.(AgentBrokerBackend)
	if !ok {
		return nil
	}
	identity, err := backend.AgentWhoAmI(ctx)
	if err != nil || identity.Frozen || identity.Principal.ID != p.PrincipalID {
		return nil
	}
	var names []string
	for _, db := range identity.Databases {
		if p.MayUseDatabase(db.Name) && db.Reason == "" && slices.Contains(db.Lanes, "brokered") &&
			len(db.Grants) > 0 {
			names = append(names, db.Name)
		}
	}
	return names
}

type CoreRead struct {
	Operation string
	Databases []string
	Database  string
	IssueID   string
	Limit     int
	State     string
	Urgency   string
	Table     string
}

type CoreReader func(context.Context, CoreRead) (any, error)

var ErrIssueMissing = errors.New("no visible issue with this ID")

func (s *Server) WithCoreReader(reader CoreReader) *Server {
	s.core = reader
	return s
}

func coreReadTools() []Tool {
	const empty = `{"type":"object","properties":{},"additionalProperties":false}`
	const list = `{"type":"object","properties":{
 "urgency":{"type":"string","enum":["now","plan","tidy"]},
 "state":{"type":"string","enum":["open","closed"]},
 "table":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":50}},
 "additionalProperties":false}`
	const one = `{"type":"object","properties":{"issue_id":{"type":["string","integer"]}},
 "required":["issue_id"],"additionalProperties":false}`
	return []Tool{
		{Name: "get_status", Description: "Check what needs attention on the databases you manage.",
			InputSchema: json.RawMessage(empty)},
		{Name: "list_issues", Description: "Find issues by urgency, table or state.",
			InputSchema: json.RawMessage(list)},
		{Name: "get_checkup", Description: "Check coverage, open work and missing evidence for one database.",
			InputSchema: json.RawMessage(empty)},
		{Name: "get_issue", Description: "Read an issue and the next action by ID from list_issues.",
			InputSchema: json.RawMessage(one)},
	}
}

func (s *Server) callCoreRead(ctx context.Context, name string, raw json.RawMessage) (any, *rpcError) {
	if s.core == nil {
		return nil, unconfigured("The fleet reader is unavailable.")
	}
	p, _ := PrincipalFromContext(ctx)
	r, err := coreReadArgs(name, raw)
	if err != nil {
		return nil, err
	}
	r.Databases = p.Databases
	if r.Database != "" {
		if !p.MayUseDatabase(r.Database) || r.Database == "all" {
			return nil, failure(codeNotPermitted, "Choose a database from list_databases.")
		}
		r.Databases = []string{r.Database}
	}
	out, e := s.core(ctx, r)
	if errors.Is(e, ErrIssueMissing) {
		return nil, failure(codeNotFound, "Choose an issue from list_issues.")
	}
	if e != nil {
		return nil, failure(codeUnavailable, "Cannot read this database right now.")
	}
	return out, nil
}

func coreReadArgs(name string, raw json.RawMessage) (CoreRead, *rpcError) {
	var in struct {
		Database string          `json:"database"`
		ID       json.RawMessage `json:"issue_id"`
		Limit    *int            `json:"limit"`
		Table    string          `json:"table"`
		State    string          `json:"state"`
		Urgency  string          `json:"urgency"`
	}
	r := CoreRead{Operation: name, Limit: 20}
	if !decodeStrict(raw, &in) {
		return r, invalid("Choose valid database and issue filters.")
	}
	r.Database, r.State, r.Table, r.Urgency = in.Database, in.State, in.Table, in.Urgency
	if in.Limit != nil {
		r.Limit = *in.Limit
	}
	if name != "list_issues" && (in.Limit != nil || in.State != "" || in.Table != "" || in.Urgency != "") {
		return r, invalid("Use list_issues for filters.")
	}
	if !slices.Contains([]string{"", "open", "closed"}, r.State) ||
		!slices.Contains([]string{"", "now", "plan", "tidy"}, r.Urgency) ||
		r.Limit < 1 || r.Limit > 50 || len(r.Table) > 256 {
		return r, invalid("Choose open or closed, a valid urgency and a limit of 1 to 50.")
	}
	if name == "get_issue" {
		if json.Unmarshal(in.ID, &r.IssueID) != nil {
			id, err := strconv.ParseInt(string(in.ID), 10, 64)
			if err != nil || id <= 0 {
				return r, invalid("Enter an issue ID from list_issues.")
			}
			r.IssueID = strconv.FormatInt(id, 10)
		}
		if r.IssueID == "" || len(r.IssueID) > 2048 {
			return r, invalid("Enter an issue ID from list_issues.")
		}
	} else if len(in.ID) > 0 {
		return r, invalid("Use get_issue for an issue ID.")
	}
	return r, nil
}

func isCoreRead(name string) bool {
	return name == "get_checkup" || name == "get_status" || name == "list_issues" || name == "get_issue"
}
