package ask

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm/prose"
)

var (
	measurements = regexp.MustCompile(`(?i)\b(n_dead_tup|n_live_tup|idx_scan)\b"?\s*[:=]\s*"?(\d+)`)
	quantities   = regexp.MustCompile(`(?i)\b(\d+(?:,\d{3})*)\s+(dead rows?|live rows?|index scans?)\b`)
	notCleaned   = regexp.MustCompile(`(?i)last[_ ](?:auto)?vacuum"?\s*[:=]?\s*"?(never|null)\b`)
	healthy      = regexp.MustCompile(`\b(healthy|fine|no problems|no issues|all clear|no action)\b`)
	cleanup      = regexp.MustCompile(`\b(no (vacuum|cleanup)|does(n't| not) need (a )?vacuum)\b`)
	recent       = regexp.MustCompile(`\b((recently|just) (vacuumed|cleaned)|(vacuumed|cleaned) recently)\b`)
	openIssue    = regexp.MustCompile(`(?i)\b(status|state)"?\s*[:=]\s*"?open\b`)
	badBackup    = regexp.MustCompile(`(?i)backup_state"?\s*[:=]\s*"?(unknown|unchecked|plan|failed)\b`)
)

type observations struct {
	counts                     map[string]map[int64]bool
	open, backupProblem, never bool
}

func observed(cited []agentloop.Evidence) observations {
	f := observations{counts: map[string]map[int64]bool{}}
	for _, ev := range cited {
		text := ev.Text
		f.open = f.open || openIssue.MatchString(text)
		f.backupProblem = f.backupProblem || badBackup.MatchString(text)
		f.never = f.never || notCleaned.MatchString(text)
		for _, match := range measurements.FindAllStringSubmatch(text, -1) {
			key := strings.ToLower(match[1])
			n, err := strconv.ParseInt(match[2], 10, 64)
			if err != nil {
				continue
			}
			if f.counts[key] == nil {
				f.counts[key] = map[int64]bool{}
			}
			f.counts[key][n] = true
		}
	}
	return f
}

func (f observations) wrongNumber(text string) bool {
	for _, m := range quantities.FindAllStringSubmatch(text, -1) {
		key := "idx_scan"
		if strings.HasPrefix(m[2], "live") {
			key = "n_live_tup"
		}
		if strings.HasPrefix(m[2], "dead") {
			key = "n_dead_tup"
		}
		n, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
		if err != nil || len(f.counts[key]) > 0 && !f.counts[key][n] {
			return true
		}
	}
	return false
}

// Contradicts evaluates claims against their own cited observations. Absent
// facts are not zero, and no unsupported diagnosis is substituted.
func Contradicts(claim string, cited []agentloop.Evidence) (string, bool) {
	f := observed(cited)
	text := strings.ToLower(claim)
	scans := f.counts["idx_scan"]
	dead := f.counts["n_dead_tup"]
	praise := healthy.MatchString(text) && !strings.Contains(text, "not healthy")
	bad := f.wrongNumber(text) || f.never && recent.MatchString(text) ||
		cleanup.MatchString(text) && len(dead) > 0 && !dead[0] ||
		praise && (f.open || f.backupProblem && strings.Contains(text, "backup")) ||
		len(scans) == 1 && scans[0] && strings.Contains(text, "index is used") ||
		len(scans) > 0 && !scans[0] && strings.Contains(text, "index is unused")
	if bad {
		return "contradicts_evidence", true
	}
	return "", false
}

func claimProblem(text string, aliases []string, issued map[string]agentloop.Evidence) string {
	var cited []agentloop.Evidence
	for _, alias := range aliases {
		cited = append(cited, issued[alias])
	}
	if why, bad := Contradicts(text, cited); bad {
		return why
	}
	// GroundClaim has already checked numeric support in this specific claim.
	if _, bad := prose.Check(text, prose.Allowed{Numbers: prose.Numbers(text)}); len(bad) > 0 {
		return bad[0].Reason
	}
	return ""
}
