package mcp

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agenttools"
	"github.com/pg-sage/sidecar/internal/llm"
)

func fencedPayload(t *testing.T, name, text string) string {
	t.Helper()
	prefix := `<data label="` + name + `">` + "\n"
	const suffix = "\n</data>"
	if !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, suffix) {
		t.Fatalf("%s missing output boundary", name)
	}
	return strings.TrimSuffix(strings.TrimPrefix(text, prefix), suffix)
}

// Every registered command goes through this boundary even if an optional
// backend is not configured in the independent invocation test.
func TestAGT05OutboundEveryTool(t *testing.T) {
	sample := json.RawMessage(`{
        "query": "SELECT /*fixture_comment*/ 1 WHERE id=777777",
        "queries": ["CALL fixture_hidden()", "SELECT 'fixture_literal'"],
        "sample_query":"DO $$ fixture_program $$",
        "application_name":"fixture first second third fourth",
        "table_comment":"fixture_metadata",
        "sqlcommenter":{"route":"/orders/:id","controller":"fixture words"},
        "id":9007199254740993,"optional":null}`)
	for _, tool := range toolDefinitions() {
		t.Run(tool.Name, func(t *testing.T) {
			out := outbound(tool.Name, toolSuccess(map[string]any{"detail": sample}))
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "fixture") || strings.Contains(string(raw), "777777") {
				t.Error("unsanitized sample")
			}
			data := out["structuredContent"].(map[string]any)
			detail := data["detail"].(map[string]any)
			if data["untrusted_note"] != agenttools.UntrustedNote ||
				detail["id"] != json.Number("9007199254740993") || detail["optional"] != nil ||
				detail["query"] != "SELECT 1 WHERE id=?" || detail["sample_query"] != "DO (text hidden)" ||
				detail["sqlcommenter"].(map[string]any)["route"] != "/orders/:id" {
				t.Error("lost type, SQL shape, attribution or warning")
			}
			text := out["content"].([]map[string]any)[0]["text"].(string)
			if !strings.HasPrefix(text, `<data label="`) || !strings.HasSuffix(text, "</data>") {
				t.Error("missing boundary")
			}
		})
	}
}

func TestAGT05InvocationCensus(t *testing.T) {
	for _, tool := range NewServer(strictBackend{newAllToolsBackend()}).Tools() {
		b := newAllToolsBackend()
		args := strictArgs(b, tool.Name)
		r := invoke(t, strictServer(b), strictContext(tool.Name), toolCall(tool.Name, args))
		if r.Error.Code != 0 {
			// Optional tools in strictBackend return the standard error result.
			if r.Error.Code == codeInvalidParams {
				t.Errorf("invalid fixture for %s", tool.Name)
			}
			continue
		}
		obj := objectMap(t, r.Result)
		text := objectMap(t, obj["content"].([]any)[0])["text"].(string)
		if !strings.HasPrefix(text, `<data label="`) || !strings.HasSuffix(text, "</data>") {
			t.Errorf("unfenced successful tool %s", tool.Name)
		}
		data, object := obj["structuredContent"].(map[string]any)
		if !object {
			data = objectMap(t, obj["_meta"])
			payload := fencedPayload(t, tool.Name, text)
			if payload != mustJSON(t, obj["structuredContent"]) {
				t.Errorf("%s lost its legacy result shape", tool.Name)
			}
		}
		if data["untrusted_note"] != agenttools.UntrustedNote {
			t.Errorf("no warning for %s", tool.Name)
		}
	}
}

func TestAGT05AuthoredSQLAndNestedFields(t *testing.T) {
	const ddl = "CREATE INDEX CONCURRENTLY x ON orders (id) WHERE status = 'open'"
	for _, tool := range []string{"lint_migration", "whatif_index", "request_change"} {
		data := map[string]any{"statement": ddl, "sql": ddl, "safer": ddl}
		got := outbound(tool, toolSuccess(data))["structuredContent"].(map[string]any)
		if got["statement"] != ddl || got["sql"] != ddl || got["safer"] != ddl {
			t.Errorf("%s lost supplied SQL", tool)
		}
	}
	keys := []string{"statement", "statements", "query", "queries", "sample_query", "normalized_query",
		"original_sql", "longest_query", "root_blocker_query", "sql", "affected_queries", "query_text"}
	for _, k := range keys {
		raw := map[string]any{k: []string{"DO $$ fixture $$", "SELECT 1"}}
		obj := outbound("sre_get_evidence", toolSuccess(raw))["structuredContent"].(map[string]any)
		if !reflect.DeepEqual(obj[k], []any{"DO (text hidden)", "SELECT 1"}) {
			t.Errorf("unhandled key %s", k)
		}
	}
	p := injectedPacket()
	p.Change.Up = ddl
	p.Untrusted.Queries = []agenttools.StatementText{"SELECT 'fixture_literal'"}
	out := outbound("get_source_fix_packet", toolSuccess(p))
	text := out["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, ddl) || strings.Contains(text, "fixture_literal") ||
		text != llm.UntrustedData("get_source_fix_packet", RenderPacket(p)) {
		t.Error("rendered migration or sample was altered incorrectly")
	}
}

func TestAGT05StatementFields(t *testing.T) {
	for _, dir := range []string{".", "../agenttools"} {
		paths, err := filepath.Glob(dir + "/*.go")
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: no sources (%v)", dir, err)
		}
		for _, p := range paths {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if ts, ok := n.(*ast.TypeSpec); ok {
					// All three exceptions represent request fields or the
					// caller's own lint input. They never carry observed SQL.
					switch ts.Name.Name {
					case "ExplainRequest", "explainArguments", "LintItem":
						return false
					}
				}
				if st, ok := n.(*ast.StructType); ok {
					for _, field := range st.Fields.List {
						if key, raw := rawSQLField(field); raw {
							t.Errorf("%s: %s must use StatementText", p, key)
						}
					}
				}
				return true
			})
		}
	}
}

func rawSQLField(field *ast.Field) (string, bool) {
	key := ""
	if field.Tag != nil {
		tag := reflect.StructTag(strings.Trim(field.Tag.Value, "`"))
		key, _, _ = strings.Cut(tag.Get("json"), ",")
	}
	if key == "" && len(field.Names) > 0 && field.Names[0].IsExported() {
		key = strings.ToLower(field.Names[0].Name)
	}
	if key != "query" && key != "queries" && key != "statement" {
		return key, false
	}
	typ := field.Type
	for {
		switch v := typ.(type) {
		case *ast.ArrayType:
			typ = v.Elt
		case *ast.StarExpr:
			typ = v.X
		case *ast.Ident:
			return key, v.Name == "string"
		default:
			return key, false
		}
	}
}

func TestAGT05MalformedAndLegacyPayloads(t *testing.T) {
	out := outbound("top_queries", toolSuccess(json.RawMessage("{")))
	if out["isError"] != true || out["structuredContent"].(map[string]any)["error"] == nil {
		t.Fatal("invalid JSON must fail closed")
	}
	data := []any{map[string]any{"query": "CALL fixture()",
		"application_names": map[string]int{
			"one two three four five": 2, "another bad,name": 1, "web": 4}}}
	out = outbound("top_queries", toolSuccess(data))
	if out["_meta"].(map[string]any)["untrusted_note"] != agenttools.UntrustedNote {
		t.Fatal("legacy lists must retain an untrusted-data warning")
	}
	entry := out["structuredContent"].([]any)[0].(map[string]any)
	names := entry["application_names"].(map[string]any)
	if entry["query"] != "CALL (text hidden)" || names["(hidden)"] != int64(3) ||
		names["web"] != json.Number("4") || len(names) != 2 {
		t.Fatal("lost samples or changed list shape")
	}
	if data[0].(map[string]any)["query"] != "CALL fixture()" {
		t.Fatal("mutated a shared result")
	}
}

func TestAGT05CandidateMigrationAndObservedEvidence(t *testing.T) {
	const ddl = "CREATE INDEX CONCURRENTLY x ON orders(id) WHERE status='open'"
	for _, name := range []string{"optimize_query", "ensure_fk_indexes"} {
		data := ChangeResult{Outcome: CandidateOutcome{
			Candidates: []ChangeCandidate{{FindingID: 9, SQL: ddl}},
		}}
		out := outbound(name, toolSuccess(data))
		outcome := out["structuredContent"].(map[string]any)["outcome"].(map[string]any)
		candidate := outcome["candidates"].([]any)[0].(map[string]any)
		if candidate["sql"] != ddl {
			t.Errorf("%s changed its generated SQL", name)
		}
	}
	tools := []string{"optimize_query", "request_change", "lint_migration", "whatif_index"}
	for _, name := range tools {
		data := map[string]any{"evidence": map[string]any{"sql": "DO $$ fixture $$"},
			"tags": map[string]any{"unexpected": map[string]any{"query": "SELECT 'fixture'"}}}
		raw, err := json.Marshal(outbound(name, toolSuccess(data)))
		if err != nil || strings.Contains(string(raw), "fixture") {
			t.Errorf("unexpected nested data via %s", name)
		}
	}
}

func TestAGT05SourceGuardRecognizesUnsafeFields(t *testing.T) {
	expr, err := parser.ParseExpr("struct { Query string; Queries []string; Statement *string }")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range expr.(*ast.StructType).Fields.List {
		if _, raw := rawSQLField(field); !raw {
			t.Errorf("missed %s", field.Names[0])
		}
	}
}
