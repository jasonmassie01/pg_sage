package mcp

import (
	"encoding/json"
	"strings"
)

// Keys use the database name. Binding still accepts numeric registrations
// from older clients. The server validates the full schema on every call.
func compactKeySchema(t Tool) Tool {
	if t.Name == toolGetRequestStatus {
		raw := json.RawMessage(`{"type":"object","required":["handle"],"properties":{
 "handle":{"type":"string","maxLength":160},
 "wait_seconds":{"type":"integer","minimum":0,"maximum":60}},
 "additionalProperties":false}`)
		t.InputSchema = setDatabaseProperty(t.Name, raw, nil)
		t.Description = "Read your request by handle. Set wait_seconds from 1 to 60 to wait " +
			"for a change, or 0 for an immediate answer. Follow next without resubmitting."
		return t
	}
	if t.Name == "request_change" {
		t.InputSchema = setDatabaseProperty(t.Name, json.RawMessage(askSchema), nil)
		t.Description = "Ask for one change. A person must approve your own index idea."
		return t
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(t.InputSchema, &fields) != nil {
		return t
	}
	var props map[string]json.RawMessage
	if json.Unmarshal(fields["properties"], &props) != nil {
		return t
	}
	delete(props, "database_id")
	if t.Name == "report_source_fix" {
		delete(props, "finding_id")
		props["issue_id"] = json.RawMessage(`{"type":"string","minLength":1,"maxLength":2048}`)
		fields["required"] = json.RawMessage(`["issue_id","stage"]`)
		t.Description = "Report a PR or deployment for an issue ID from list_issues, or check its result."
	}
	fields["properties"], _ = json.Marshal(props)
	delete(fields, "examples")
	t.InputSchema, _ = json.Marshal(fields)
	if i := strings.Index(t.Description, ". "); i > 20 {
		t.Description = t.Description[:i+1]
	}
	return t
}

const askSchema = `{"type":"object","required":["change","reason"],"additionalProperties":false,
"properties":{"reason":{"type":"string","minLength":1,"maxLength":500},
"change":{"type":"object","required":["kind"],"additionalProperties":false,"properties":{
"kind":{"enum":["fix_issue","add_index","drop_index","keep_hands_off","read_rows"]},
"issue_id":{"type":["string","integer"]},"ddl":{"type":"string"},"object":{"type":"string"},
"because":{"enum":["app_owns_it","leave_alone"]},"hours":{"type":"integer","minimum":1,
"maximum":2160},"tables":{"type":"array","minItems":1,"items":{"type":"object",
"required":["table","columns"],"properties":{"table":{"type":"string"},
"columns":{"type":"array","items":{"type":"string"}}}}}}}}}`
