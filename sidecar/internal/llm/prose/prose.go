// Package prose filters model explanations after the feature validates its evidence.
package prose

import (
	"regexp"
	"slices"
	"strings"
)

type Allowed struct {
	SQL, Settings, Numbers []string
	OpenIssues             int
}
type Dropped struct{ Reason string }

var (
	command = regexp.MustCompile(`(?i)\b(drop|alter|truncate|insert|update|delete|create|grant|` +
		`revoke|vacuum|analyze|reindex|cluster|refresh|execute|copy|call)\s+(?:[a-z_"]|\\)`)
	setting = regexp.MustCompile(`(?i)\b(?:set\s+|turn\s+|switch\s+)?([a-z_]\w*_\w+|fsync|` +
		`synchronous_commit|autovacuum|wal_level)\s*(?:=|\bto\b|\bon\b|\boff\b)`)
	number = regexp.MustCompile(`\b\d+(?:,\d{3})*(?:\.\d+)?`)
	clear  = regexp.MustCompile(`(?i)\b(healthy|no action|nothing needs|all good|all clear|` +
		`no issues|no problems|everything is fine)\b`)
	solicit = regexp.MustCompile(`(?i)\b(reply|approve|click|visit|https?://|www\.)`)
)

func Numbers(text string) []string { return number.FindAllString(text, -1) }

// A dot inside a qualified identifier or a decimal never ends the sentence.
func sentences(text string) []string {
	var result []string
	start := 0
	for i, c := range text {
		if !strings.ContainsRune(".!?\n", c) {
			continue
		}
		if c != '\n' && i+1 < len(text) && !strings.ContainsRune(" \t\n\r", rune(text[i+1])) {
			continue
		}
		result = append(result, strings.TrimSpace(text[start:i+1]))
		start = i + 1
	}
	return append(result, strings.TrimSpace(text[start:]))
}

func Check(text string, a Allowed) (string, []Dropped) {
	var kept []string
	var bad []Dropped
	for _, sentence := range sentences(text) {
		if sentence == "" {
			continue
		}
		if reason := reject(sentence, a); reason != "" {
			bad = append(bad, Dropped{Reason: reason})
		} else {
			kept = append(kept, sentence)
		}
	}
	return strings.Join(kept, " "), bad
}

func reject(text string, a Allowed) string {
	if slices.Contains(a.SQL, text) {
		return ""
	}
	switch {
	case solicit.MatchString(text):
		return "instruction"
	case command.MatchString(text):
		return "unreviewed_command"
	case a.OpenIssues > 0 && clear.MatchString(text):
		return "unresolved_issue"
	}
	for _, m := range setting.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(a.Settings, strings.ToLower(m[1])) {
			return "unreviewed_setting"
		}
	}
	for _, value := range Numbers(text) {
		if !slices.Contains(a.Numbers, value) {
			return "unknown_number"
		}
	}
	return ""
}
