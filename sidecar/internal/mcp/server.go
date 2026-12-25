package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode"
)

// Server is pg_sage's MCP server: protocol handling, tool registry,
// scope and database checks, and routing to the backends.
type Server struct {
	access    AccessCheck
	core      CoreReader
	change    ChangeHandler
	backend   Backend
	tools     []Tool
	directory Directory
	version   string
	// events and waiters serve wait_for_decision (mcp-01b).
	events  DecisionEvents
	waiters *waiterPool
}

// NewServer returns a server over backend. Backends that also implement
// the optional tool interfaces (facts, investigations, coding-agent
// tools, ...) serve those tools; the others report them unavailable.
func NewServer(backend Backend) *Server {
	return &Server{backend: backend, tools: toolDefinitions(), version: "dev",
		waiters: newWaiterPool()}
}

// WithDirectory sets the fleet the server validates `database` against.
func (s *Server) WithDirectory(directory Directory) *Server {
	s.directory = directory
	return s
}

// WithVersion sets the version reported in serverInfo.
func (s *Server) WithVersion(version string) *Server {
	if version != "" {
		s.version = version
	}
	return s
}

// Tools returns every tool definition (without per-caller database enums).
func (s *Server) Tools() []Tool { return append([]Tool(nil), s.tools...) }

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
	// retryAfter is the known wait before a retry (ux-05f); retryKnown
	// tells a known zero from none. unconfigured marks an unavailable
	// feature only a person can switch on, so no retry is suggested.
	retryAfter   time.Duration
	retryKnown   bool
	unconfigured bool
}

// toolFamily routes one family of tools.
type toolFamily func(s *Server, ctx context.Context, name string,
	arguments json.RawMessage) (any, *rpcError)

func familyOf(name string) toolFamily {
	switch _, runbook := runbookToolNames[name]; {
	case isCoreRead(name):
		return (*Server).callCoreRead
	case sreToolNames[name] || runbook:
		return (*Server).callSRETool
	case signalToolNames[name]:
		return (*Server).callSignalTool
	case sreActionToolNames[name]:
		return (*Server).callSREActionTool
	case sreMaintenanceToolNames[name]:
		return (*Server).callSREMaintenanceTool
	case autonomyToolNames[name]:
		return (*Server).callAutonomyTool
	case factToolNames[name]:
		return (*Server).callFactTool
	case planToolNames[name]:
		return (*Server).callPlanTool
	case specialistToolNames[name]:
		return (*Server).callSpecialistTool
	case agentToolNames[name]:
		return (*Server).callAgentTool
	case askToolNames[name]:
		return (*Server).callAskTool
	case fleetToolNames[name]:
		return (*Server).callFleetTool
	case requestStatusToolNames[name]:
		return (*Server).callRequestStatusTool
	case upgradeToolNames[name]:
		return (*Server).callUpgradeTool
	case workloadPackToolNames[name]:
		return (*Server).callWorkloadPackTool
	case agentBrokerToolNames[name]:
		return (*Server).callAgentBrokerTool
	}
	if family, ok := singleToolFamilies[name]; ok {
		return family
	}
	return (*Server).callIntentTool
}

// singleToolFamilies route the tools that are a family of one.
var singleToolFamilies = map[string]toolFamily{
	toolGetInbox: (*Server).callInboxTool, toolGetOutcomes: (*Server).callOutcomesTool,
	toolRestoreDrills: (*Server).callDrillTool, toolReviewGrade: (*Server).callReviewTool,
	toolReviewScorecard: (*Server).callReviewScorecardTool,
	toolCheckPressure:   (*Server).callPressureTool, toolWhyNot: (*Server).callWhyNotTool,
	toolRequestCapability: (*Server).callGrantTool, "list_databases": (*Server).listDatabases,
}

// callTool answers tools/call. Protocol problems (an unknown tool,
// params that are not a call) are JSON-RPC errors; everything the caller
// can correct is an isError result.
func (s *Server) callTool(ctx context.Context, raw json.RawMessage) (map[string]any,
	*rpcError) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &call); err != nil || call.Name == "" {
		return nil, failure(codeInvalidParams, "invalid tool call: name is required")
	}
	if !knownTool(call.Name) {
		return nil, failure(codeInvalidParams, "Unknown tool: "+printableName(call.Name))
	}
	arguments, ok := objectArguments(call.Arguments)
	if !ok {
		return nil, failure(codeInvalidParams, "tool arguments must be a JSON object")
	}
	if failed := checkToolCall(ctx, call.Name, arguments); failed != nil {
		return s.callError(call.Name, arguments, failed), nil
	}
	ctx, bound, failed := s.bindDatabase(ctx, call.Name, arguments)
	if failed != nil {
		return s.callError(call.Name, arguments, failed), nil
	}
	arguments = bound
	ctx = bindAgentRef(ctx, call.Name)
	result, failed := familyOf(call.Name)(s, ctx, call.Name, arguments)
	if failed != nil {
		if failed.Code == codeCancelled {
			return nil, failed
		}
		return s.callError(call.Name, arguments, failed), nil
	}
	out, ok := result.(map[string]any)
	if !ok {
		out = toolSuccess(result)
	}
	if p, _ := PrincipalFromContext(ctx); p.Toolsets != nil && call.Name == toolGetRequestStatus {
		coreStatus(out)
	}
	out = withHeldFields(ctx, call.Name, arguments, out)
	return outbound(call.Name, out), nil
}

func checkToolCall(ctx context.Context, name string, arguments json.RawMessage) *rpcError {
	if failed := databasesUnavailable(ctx); failed != nil {
		return failed
	}
	if p, _ := PrincipalFromContext(ctx); !hasToolset(p, name) {
		return failure(codeToolset,
			"Ask an administrator to enable the "+toolsetFor(name)+" toolset on this key.")
	}
	if failed := authorizeTool(ctx, name, arguments); failed != nil {
		return failed
	}
	if failed := checkHandoffArguments(name, arguments); failed != nil {
		return failed
	}
	return nil
}

// objectArguments returns the arguments when they are a JSON object
// (absent or null count as {}).
func objectArguments(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return json.RawMessage(`{}`), true
	}
	return trimmed, trimmed[0] == '{' && json.Valid(trimmed)
}

// printableName bounds an unknown tool name before it is echoed.
func printableName(name string) string {
	out := make([]rune, 0, 64)
	for _, r := range name {
		if len(out) == 64 {
			return string(out) + "..."
		}
		if unicode.IsPrint(r) && r != '<' && r != '>' {
			out = append(out, r)
		}
	}
	return string(out)
}

// toolSuccess keeps the typed payload until the final outbound boundary.
// This lets approval handles and Markdown renderers see their native types.
func toolSuccess(result any) map[string]any {
	return map[string]any{"structuredContent": result}
}

// toolResult wraps a tool's result, or maps its error.
func toolResult(result any, err error) (any, *rpcError) {
	if err == nil {
		return toolSuccess(result), nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, failure(codeCancelled, "request cancelled")
	}
	return nil, failure(codeInternal, "internal error")
}

func decodeArguments(raw json.RawMessage, target any) bool {
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	return json.Unmarshal(raw, target) == nil
}
func emptyJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null" || string(raw) == "{}"
}
func failure(code int, message string) *rpcError {
	return &rpcError{Code: code, Message: message}
}
func encodeResponse(response rpcResponse) []byte { raw, _ := json.Marshal(response); return raw }
