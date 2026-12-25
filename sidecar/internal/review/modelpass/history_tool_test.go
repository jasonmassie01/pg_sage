package modelpass

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/sqlast"
)

// Both builds expose the bounded summary. Only the parser build may
// advertise SQL. Runtime and invalid requests are covered at the coordinator.
func TestHistorySchemaMatchesParser(t *testing.T) {
	t.Parallel()
	tool := historyTool(Deps{})
	var doc struct {
		Properties map[string]struct {
			Type      string
			Maximum   int
			Minimum   int
			MaxLength int
		}
		Required             []string
		AdditionalProperties bool
	}
	if err := json.Unmarshal(tool.Parameters, &doc); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(tool.Parameters, &fields); err != nil ||
		string(fields["additionalProperties"]) != "false" {
		t.Fatalf("missing explicit additionalProperties denial: %v", err)
	}
	hours := doc.Properties["hours"]
	if tool.Name != "read_review_history" || tool.Cost != 1 || hours.Type != "integer" ||
		hours.Minimum != 1 || hours.Maximum != 24 || doc.AdditionalProperties ||
		len(doc.Required) != 1 || doc.Required[0] != "hours" {
		t.Fatalf("unexpected profile: %+v", tool)
	}
	sql, ok := doc.Properties["sql"]
	if ok != sqlast.Available() || ok && (sql.Type != "string" || sql.MaxLength != 512 ||
		!strings.Contains(tool.Description, "review_hourly") ||
		!strings.Contains(tool.Description, "review_coverage")) {
		t.Fatalf("parser availability mismatch %+v", tool)
	}
}
