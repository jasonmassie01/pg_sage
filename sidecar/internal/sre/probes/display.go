package probes

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// rowLimitParam is the row limit every catalog SQL takes as $1.
const rowLimitParam = "LIMIT $1"

// identityPrefix starts the first line of every catalog SQL, its identity
// comment.
const identityPrefix = "/* pg_sage sre:"

var anyPositionalParam = regexp.MustCompile(`\$[0-9]`)

// DisplaySQL renders an argument-free catalog probe as standalone SQL an
// operator can run (a case's read-only diagnostic, playbooks-04): the
// lowest variant, which every supported server runs, with LIMIT $1
// replaced by the spec's MaxRows. It keeps the probe's identity comment
// first, its current_database() scope and its row cap, and reads the
// sessions as they are when it runs, in any transaction (freshSnapshot).
// It is display text only: the runner's read-only transaction,
// search_path and timeouts do not apply, so the caller states them.
// Probes that take arguments, read an extension through a run-time
// schema, or read pg_sage's history store are refused.
func DisplaySQL(id ID) (string, error) {
	s, ok := Catalog().Spec(id)
	switch {
	case !ok:
		return "", fmt.Errorf("probe %q is not in the catalog", id)
	case s.Args != ArgsNone || s.QueryScoped:
		return "", fmt.Errorf("probe %q takes arguments; only argument-free probes "+
			"render as display SQL", id)
	case s.Extension != "":
		return "", fmt.Errorf("probe %q reads extension %s through a schema resolved "+
			"at run time; it has no display SQL", id, s.Extension)
	case s.History:
		return "", fmt.Errorf("probe %q reads pg_sage's history store; it has no "+
			"display SQL", id)
	}
	sql := s.Variants[0].SQL
	if !strings.Contains(sql, rowLimitParam) {
		return "", fmt.Errorf("probe %q SQL has no %s row limit to inline", id, rowLimitParam)
	}
	out := strings.ReplaceAll(sql, rowLimitParam, "LIMIT "+strconv.Itoa(s.MaxRows))
	if anyPositionalParam.MatchString(out) {
		return "", fmt.Errorf("probe %q SQL keeps a positional parameter besides its "+
			"row limit", id)
	}
	return freshSnapshot(id, out, s.MaxRows)
}

// freshSnapshot makes a rendered probe read the server as it is when the
// statement runs. A backend keeps its first read, in a transaction, of
// every session's activity (pg_stat_activity, pg_stat_progress_*) and of
// the cumulative statistics until the transaction ends, while
// pg_ls_tmpdir(), pg_locks and clock_timestamp() are read live: in an
// operator's transaction, a probe after the first would pair live rows
// with sessions as an earlier statement saw them (a new temp file holder
// "gone", a VACUUM started since missing). The probe therefore runs
// through LATERAL after pg_stat_clear_snapshot(), which discards that
// read, so its own first read takes a new one; OFFSET 0 keeps the planner
// from flattening the probe out of the LATERAL subquery. Columns and row
// order are the probe's; the outer LIMIT repeats its cap.
func freshSnapshot(id ID, sql string, maxRows int) (string, error) {
	identity, body, ok := strings.Cut(sql, "\n")
	if !ok || !strings.HasPrefix(identity, identityPrefix) {
		return "", fmt.Errorf("probe %q SQL does not start with its identity comment line", id)
	}
	return identity + "\n" +
		"/* sessions as they are now, not as this transaction first read them */\n" +
		"SELECT probe.* FROM pg_catalog.pg_stat_clear_snapshot() AS fresh(cleared)\n" +
		"CROSS JOIN LATERAL (SELECT * FROM (\n" + body +
		"\n) AS p WHERE fresh.cleared IS NOT NULL OFFSET 0) AS probe\n" +
		"LIMIT " + strconv.Itoa(maxRows), nil
}
