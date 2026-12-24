package ask

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

const StatusChecks = "answered_by_checks"

type Question struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func Questions(db string) []Question {
	return []Question{
		{"ok", "Am I OK?"},
		{"next", "What should I do next?"},
		{"slow", "Is something slow?"},
		{"space", "How much space is left?"},
		{"backup", "Are my backups OK?"},
		{"last", "Did the last change help?"},
		{"waiting", "What waits for my yes?"},
		{"week", "What changed this week?"},
		{"alone", "What may pg_sage do alone?"},
		{"told", "Will you tell me if " + db + " goes down?"},
	}
}

type pattern struct {
	id string
	re *regexp.Regexp
}

var questionPatterns = []pattern{
	{"backup", regexp.MustCompile(`\bback.?ups?\b|\brestor`)},
	{"space", regexp.MustCompile(`\b(space|disks?|storage|(is|getting|almost|nearly) full)\b`)},
	{"told", regexp.MustCompile(`\btell me if\b|\bnotif|\bgo(es)? down\b`)},
	{"last", regexp.MustCompile(`\blast change\b|\bdid (it|this|that|the)\b.*\bhelp\b`)},
	{"waiting", regexp.MustCompile(`\bwait(s|ing)? for (me|my)\b|\bwhat('s| is)? wait|\bapprov|\bmy yes\b`)},
	{"week", regexp.MustCompile(`\bthis week\b|\bwhat changed\b|\blately\b`)},
	{"alone", regexp.MustCompile(`\balone\b|\bpermissions?\b|\ballowed to\b`)},
	{"slow", regexp.MustCompile(`\b(slow(er|ly)?|fast(er)?|speed)\b`)},
	{"next", regexp.MustCompile(`\b(next|should i|to do)\b`)},
	{"ok", regexp.MustCompile(`\b(ok(ay)?|fine|wrong|healthy|broken?)\b`)},
}

func Match(text, db string, model bool) string {
	for _, q := range Questions(db) {
		if q.Text == text {
			return q.ID
		}
	}
	if model {
		return ""
	}
	text = strings.ToLower(strings.Join(strings.Fields(text), " "))
	for _, p := range questionPatterns {
		if p.re.MatchString(text) {
			return p.id
		}
	}
	return ""
}

func (s *Service) question(c Caller, r Request) (string, error) {
	if r.QuestionID == "" {
		return checkRequest(c, r)
	}
	if r.Question != "" || s.d.Checks == nil {
		return "", fmt.Errorf("%w: send one available question id", ErrInvalid)
	}
	for _, q := range Questions(s.d.Database) {
		if q.ID == r.QuestionID {
			r.Question = q.Text
			return checkRequest(c, r)
		}
	}
	return "", fmt.Errorf("%w: unknown question id", ErrInvalid)
}

func (s *Service) fromChecks(ctx context.Context, text string) (Answer, bool) {
	if s.d.Checks == nil {
		return Answer{}, false
	}
	id := Match(text, s.d.Database, s.modelOn())
	if id == "" {
		return Answer{}, false
	}
	reply := s.d.Checks(ctx, id)
	if reply == "" {
		reply = "The check is unavailable. Try again after the next collection."
	}
	return Answer{Database: s.d.Database, Question: text, Status: StatusChecks, ReadOnly: true,
		Statements: []Statement{{Text: reply}}, Text: reply, Stop: "checks"}, true
}

func (s *Service) Questions() ([]Question, error) {
	if !s.d.Config.Enabled {
		return nil, ErrDisabled
	}
	if s.d.Checks == nil {
		return []Question{}, nil
	}
	return Questions(s.d.Database), nil
}
