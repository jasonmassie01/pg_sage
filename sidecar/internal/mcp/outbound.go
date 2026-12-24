package mcp

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/pg-sage/sidecar/internal/agenttools"
	"github.com/pg-sage/sidecar/internal/llm"
)

// outbound is the last step after status handles have been attached. Decode
// into a fresh tree to cover embedded JSON without mutating shared records.
// UseNumber preserves int64 identifiers in nested transcripts and handles.
func outbound(tool string, out map[string]any) map[string]any {
	if out["isError"] == true {
		return out
	}
	result := out["structuredContent"]
	raw, err := json.Marshal(result)
	if err != nil {
		return toolError(failure(codeInternal, "cannot encode tool result"))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return toolError(failure(codeInternal, "cannot read tool result"))
	}
	tree = cleanResult(tool, "", tree)
	if object, ok := tree.(map[string]any); ok {
		object["untrusted_note"] = agenttools.UntrustedNote
	} else {
		// Legacy tools may return a bare list. Keep its JSON type.
		out["_meta"] = map[string]any{"untrusted_note": agenttools.UntrustedNote}
	}
	raw, err = json.Marshal(tree)
	if err != nil {
		return toolError(failure(codeInternal, "cannot encode sanitized result"))
	}
	label, text := tool, string(raw)
	switch v := result.(type) {
	case agenttools.Packet:
		text = RenderPacket(v)
	}
	if tool == "agent_query" {
		label = "agent_query_rows"
	}
	out["structuredContent"] = tree
	out["content"] = []map[string]any{{"type": "text", "text": llm.UntrustedData(label, text)}}
	return out
}

func cleanResult(tool, key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		if key == "application_names" {
			return cleanApplicationNames(x)
		}
		for k, val := range x {
			child := strings.ToLower(k)
			if s, ok := val.(string); ok {
				if key == "tags" || key == "sqlcommenter" {
					x[k] = agenttools.SafeTag(s)
					continue
				}
				if authoredSQL(tool, key, child) {
					continue
				}
			}
			x[k] = cleanResult(tool, child, val)
		}
	case []any:
		for i, val := range x {
			x[i] = cleanResult(tool, key, val)
		}
	case string:
		return cleanSample(key, x)
	}
	return v
}

// Exempt only SQL that the caller supplied or pg_sage generated. Evidence
// nested alongside it may contain a database's own samples and stays guarded.
func authoredSQL(tool, parent, key string) bool {
	if key != "sql" && key != "statement" {
		return false
	}
	switch tool {
	case "lint_migration":
		return parent == "" || parent == "statements"
	case "whatif_index":
		return parent == ""
	case "request_change", "apply_migration":
		return parent == "" || parent == "actions" || parent == "candidates"
	case "optimize_query", "ensure_fk_indexes":
		return parent == "candidates"
	}
	return false
}

func cleanSample(key, s string) string {
	switch key {
	case "table_comment":
		return "(hidden)"
	case "application_name", "application_names":
		return agenttools.SafeApplicationName(s)
	case "sql", "statement", "query", "queries", "statements", "query_text", "sample_query",
		"normalized_query", "original_sql", "longest_query", "root_blocker_query", "affected_queries":
		safe, _ := agenttools.SafeStatement(s)
		return safe
	}
	return s
}

func cleanApplicationNames(names map[string]any) map[string]any {
	out := make(map[string]any, len(names))
	var hidden int64
	for name, v := range names {
		safe := agenttools.SafeApplicationName(name)
		if count, ok := v.(json.Number); ok && safe == "(hidden)" {
			if n, err := count.Int64(); err == nil && n >= 0 {
				hidden += n
				out[safe] = hidden
			}
		} else if safe != "(hidden)" {
			out[safe] = v
		}
	}
	return out
}
