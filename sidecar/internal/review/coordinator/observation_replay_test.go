//go:build reviewbench

package coordinator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// All cases have independent result directories and no provider.
func TestReplayKeepsEvidenceMissingness(t *testing.T) {
	for _, measured := range []bool{true, false} {
		name := "unavailable"
		if measured {
			name = "zero"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			facts := map[string]json.RawMessage{"observations": json.RawMessage(
				`{"hourly":[{"hour":"2026-11-01T10:00:00Z"},{"hour":"2026-11-01T11:00:00Z"}]}`)}
			orig := string(facts["observations"])
			replayFacts(t, facts)
			if string(facts["observations"]) != orig {
				t.Fatal("normalization erased the original timestamps")
			}
			result := benchTrial{Facts: facts, Waiting: !measured}
			original := benchTrial{Pack: "source-digest"}
			if measured {
				err := json.Unmarshal([]byte(`{"query_id":"42","prior_calls":10,"calls":20,
     "prior_exec_ms":1,"recent_exec_ms":0}`), &result.Discovery)
				if err != nil {
					t.Fatal(err)
				}
				result.Discovery.Pilot = &Pilot{Database: "private_db", PhysicalDatabase: "private_db"}
			}
			saveReplay(t, dir, "trial.json", []byte("source"), original, result, 0)
			raw, err := os.ReadFile(filepath.Join(dir, "trial.json"))
			if err != nil {
				t.Fatal(err)
			}
			assertReplayFields(t, raw, original.Pack, measured)
		})
	}
}

func assertReplayFields(t *testing.T, raw []byte, source string, measured bool) {
	t.Helper()
	var doc struct {
		Discovery  map[string]json.RawMessage
		Facts      map[string]json.RawMessage
		Ratio      *float64
		SourcePack string `json:"source_pack"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Facts["observations"] == nil {
		t.Fatalf("missing facts: %v", err)
	}
	if doc.SourcePack != source || strings.Contains(string(raw), "private_db") {
		t.Fatal("lost source digest or exposed disposable database")
	}
	_, present := doc.Discovery["recent_exec_ms"]
	if present != measured || (doc.Ratio != nil) != measured || (measured && *doc.Ratio != 0) {
		t.Fatalf("wrong timing fields for measured=%v: %+v", measured, doc)
	}
}
