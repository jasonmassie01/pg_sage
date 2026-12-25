package ask

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestQuestionsCoverage(t *testing.T) {
	qs := Questions("shop")
	if len(qs) != 10 {
		t.Fatalf("got %d questions", len(qs))
	}
	seen := map[string]bool{}
	for _, q := range qs {
		if q.ID == "" || seen[q.ID] || Match(q.Text, "shop", true) != q.ID {
			t.Fatalf("invalid or duplicate %+v", q)
		}
		seen[q.ID] = true
	}
	for id, phrases := range map[string]string{
		"ok":      "is anything broken|is it okay|anything wrong|healthy?",
		"next":    "what should I do|next step|things to do|next?",
		"slow":    "why is my full text search slow|speed|getting slower|faster?",
		"space":   "is it getting full|storage|any space|my disks",
		"backup":  "Should I worry about backups?|restore|back ups|back-up",
		"last":    "did that help|did this help|last change|did it ever help",
		"waiting": "my yes|what is waiting|approval|waits for me",
		"week":    "this week|lately|what changed|what changed lately",
		"alone":   "permissions|alone|what is allowed to happen|permission",
		"told":    "tell me if|notifications|go down|goes down",
		"":        "Write me a poem|is a session waiting for a lock|help|   ",
	} {
		for _, p := range strings.Split(phrases, "|") {
			if got := Match(p, "shop", false); got != id {
				t.Errorf("%q = %s want %s", p, got, id)
			}
			if got := Match(p, "shop", true); got != "" {
				t.Errorf("captured custom prompt %q", p)
			}
		}
	}
}

func TestBuiltinNeverNeedsModel(t *testing.T) {
	s := &Service{d: Deps{Database: "shop", Config: config.AskConfig{Enabled: true},
		Checks: func(ctx context.Context, id string) string { return "Read " + id }}}
	for _, q := range Questions("shop") {
		prompt, err := s.question(Caller{Actor: "user:1"}, Request{QuestionID: q.ID})
		if err != nil || prompt != q.Text {
			t.Errorf("resolve %v %q", err, prompt)
		}
		a, err := s.answer(t.Context(), Caller{}, prompt, nil)
		if err != nil || a.Status != StatusChecks || a.Tokens != 0 || len(a.Actions) != 0 ||
			len(a.Statements) != 1 || a.Text != "Read "+q.ID || !a.ReadOnly {
			t.Fatalf("answer %+v, %v", a, err)
		}
	}
	for _, bad := range []Request{{QuestionID: "missing"}, {QuestionID: "ok", Question: "bad"}} {
		if _, err := s.question(Caller{Actor: "user:1"}, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
