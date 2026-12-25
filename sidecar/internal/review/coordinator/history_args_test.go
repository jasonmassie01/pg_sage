package coordinator

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// This decoder has no state, external dependencies or transitions.
func TestReviewHistoryStrictArguments(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"", "{}", "[]", "null", `{"hours":0}`, `{"hours":25}`, `{"hours":"1"}`,
		`{"hours":1,"sql":null}`, `{"hours":1,"sql":""}`, `{"hours":1,"sql":12}`,
		`{"hours":2,"hours":3}`, `{"hours":2,"\u0068ours":3}`, `{"hours":2}{}`,
		`{"HOURS":2}`, `{"hours":1,"database_id":1}`, `{"hours":1,"target":"prod"}`,
		`{"sql":"SELECT calls FROM review_hourly"}`, strings.Repeat(" ", 2048) + `{"hours":1}`,
	} {
		if _, err := decodeHistory(json.RawMessage(raw)); !errors.Is(err, agentloop.ErrInvalidArgs) {
			t.Errorf("accepted %q: %v", raw, err)
		}
	}
	q, err := decodeHistory(json.RawMessage(`{"hours":24}`))
	if err != nil || q.hours != 24 || q.view != "review_hourly" {
		t.Fatalf("summary %+v %v", q, err)
	}
}

// Whitespace still counts toward the wire limit. No database or shared state.
func TestReviewHistoryArgumentByteBoundary(t *testing.T) {
	t.Parallel()
	const args = `{"hours":1}`
	limit := json.RawMessage(strings.Repeat(" ", 2048-len(args)) + args)
	q, err := decodeHistory(limit)
	if err != nil || q.hours != 1 || q.view != "review_hourly" {
		t.Fatalf("exact limit rejected: %+v %v", q, err)
	}
	if _, err = decodeHistory(append(limit, ' ')); !errors.Is(err, agentloop.ErrInvalidArgs) {
		t.Fatalf("accepted valid JSON one byte over the limit: %v", err)
	}
}
