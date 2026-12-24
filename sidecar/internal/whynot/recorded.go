package whynot

import "time"

// Recorded reuses the dictionary without re-running the gate. Never echo
// an unmapped code or interpolate a raw policy explanation into the reply.
func Recorded(reason string, database ...string) (string, string, *Fix) {
	m, ok := mappingFor(reason)
	if !ok {
		return "review_required", "Review the latest decision in the change history.", nil
	}
	if reason == "authorized" {
		return reason, "The last decision allowed this change. Check its execution history.", nil
	}
	if len(database) == 0 || database[0] == "" || m.fix.kind == fixCard {
		return reason, m.sentence, nil
	}
	in := Inputs{Database: database[0], Now: time.Now().UTC()}
	return reason, m.sentence, resolveFix(m.fix, in, "")
}
