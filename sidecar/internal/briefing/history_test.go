package briefing

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHistoricalBriefingsKeepReceiptsWithoutModelJudgments(t *testing.T) {
	r := Record{ID: 17, LLMUsed: true, ContentText: "All healthy", ContentJSON: json.RawMessage(
		`{"total_open":17,"digest":{"headline":"Nothing needs your attention","headline_source":"model","counts":{"needs_you":7}}}`)}
	got := historicalView(r)
	if got.ID != 17 || !got.LLMUsed || strings.Contains(got.ContentText, "healthy") ||
		strings.Contains(string(got.ContentJSON), "Nothing needs") || !strings.Contains(got.ContentText, "7 need you") ||
		!strings.Contains(string(got.ContentJSON), `"total_open":17`) {
		t.Fatalf("view %+v", got)
	}
	if !strings.Contains(string(r.ContentJSON), "Nothing needs") {
		t.Fatal("rewrote source record")
	}
	current := Record{ContentText: "Check shop."}
	if historicalView(current).ContentText != current.ContentText {
		t.Fatal("rewrote structured output")
	}
}
