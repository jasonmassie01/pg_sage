package api

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
)

// routeSummaries is keyed by the exact registered method and path. The
// router matrix checks each mode against route_scopes.golden. Generation
// joins those same rows to this independent, human-written description.
//
//go:embed route_summaries.tsv
var routeSummaries string

const referenceStart = "<!-- BEGIN API ROUTES -->"
const referenceEnd = "<!-- END API ROUTES -->"

func summaryIndex() (map[string]string, error) {
	out := map[string]string{}
	for n, s := range strings.Split(strings.TrimSpace(routeSummaries), "\n") {
		pattern, description, ok := strings.Cut(s, "\t")
		description = strings.TrimSpace(description)
		if !ok || pattern == "" || description == "" || out[pattern] != "" || strings.Contains(description, "|") {
			return nil, fmt.Errorf("invalid or duplicate route summary on line %d", n+1)
		}
		out[pattern] = description
	}
	return out, nil
}

func referenceRow(raw string, index map[string]string) (string, error) {
	_, s, _ := strings.Cut(raw, " ")
	pattern, access, ok := strings.Cut(s, " gate:")
	gate, scope, both := strings.Cut(access, " scope:")
	summary := index[pattern]
	if !ok || !both || gate == "" || scope == "" || summary == "" {
		return "", fmt.Errorf("incomplete registration or missing summary for %q", raw)
	}
	if scope == "-" {
		scope = "—"
	}
	return fmt.Sprintf("| `%s` | %s | %s | %s |\n", pattern, gate, scope, summary), nil
}

// RenderReference updates only the marked block in the API guide.
// It accepts the registry snapshot that is independently compared to each
// live router. The generator does not need credentials or a running server.
func RenderReference(page, registry string) (string, error) {
	before, rest, start := strings.Cut(strings.ReplaceAll(page, "\r\n", "\n"), referenceStart)
	_, after, end := strings.Cut(rest, referenceEnd)
	if !start || !end || strings.Contains(after, referenceStart) {
		return "", fmt.Errorf("expected one pair of API reference markers")
	}
	index, err := summaryIndex()
	if err != nil {
		return "", err
	}
	var rows []string
	for _, s := range strings.Split(strings.TrimSpace(registry), "\n") {
		row, err := referenceRow(strings.TrimSpace(s), index)
		if err != nil {
			return "", err
		}
		rows = append(rows, row)
	}
	slices.Sort(rows)
	var b strings.Builder
	b.WriteString(before + referenceStart + "\n\n")
	b.WriteString(referenceGuide)
	for _, s := range slices.Compact(rows) {
		b.WriteString(s)
	}
	b.WriteString("\n" + referenceEnd + after)
	return b.String(), nil
}

const referenceGuide = "A route appears when its feature and storage are available. " +
	"The same route can have different access requirements across deployment modes.\n\n" +
	"For JSON errors, branch on `code`. Show `error` and `fix`, and retain `ref` for support. " +
	"Common responses include `session_ended` (401), `not_allowed` (403), " +
	"`not_found` (404), `wrong_method` (405) and `too_many_requests` (429). " +
	"Honor `Retry-After` on 429 and 503. A failed write may need fresh review before retrying.\n\n" +
	"The access column gives the minimum route gate. Self-authenticating routes check their " +
	"own credentials. The database column describes the source of the database name or " +
	"the restriction. Aggregates include only visible databases. Fleet-only routes " +
	"require access across the fleet. A dash means no extra scope declared at this gate.\n\n" +
	"| Method and path | Access | Database | Purpose |\n|---|---|---|---|\n"
