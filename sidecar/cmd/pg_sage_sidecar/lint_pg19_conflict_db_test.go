package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const (
	conflictCLIRule   = "dml_conflict_select"
	conflictCLIAdvice = "Test both insert and conflict paths with concurrent writers"
)

// Each invocation has its own connection. TestReviewConcurrent covers parallel reviews.
func TestPG19ConflictCLI(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "conflict_cli")
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatalf("connect to CLI fixture: %v", err)
	}
	defer func() {
		if err := conn.Close(t.Context()); err != nil {
			t.Errorf("close CLI fixture: %v", err)
		}
	}()
	if _, err := conn.Exec(t.Context(), `CREATE SCHEMA app;
		CREATE TABLE app.items (id integer PRIMARY KEY, v text NOT NULL);
		INSERT INTO app.items VALUES (1, 'old');
		ANALYZE app.items`); err != nil {
		t.Fatalf("create CLI fixture: %v", err)
	}
	version, before := conflictCLISnapshot(t, conn)
	env := map[string]string{lintDSNEnv: dsn}
	for _, input := range conflictCLICases() {
		checkConflictCLI(t, env, version, input)
	}
	if v, after := conflictCLISnapshot(t, conn); version != v || before != after {
		t.Errorf("CLI changed fixture: (%d, %s) -> (%d, %s)", version, before, v, after)
	}
}

func conflictCLISnapshot(t *testing.T, conn *pgx.Conn) (int, string) {
	t.Helper()
	const query = `SELECT current_setting('server_version_num')::int,
		string_agg(id::text || ':' || v, ',' ORDER BY id), min(xmin::text || '/' || ctid::text)
		FROM app.items`
	var version int
	var rows, tuple string
	if err := conn.QueryRow(t.Context(), query).Scan(&version, &rows, &tuple); err != nil {
		t.Fatalf("read CLI fixture: %v", err)
	}
	if version < 140000 || rows != "1:old" || tuple == "" {
		t.Fatalf("unexpected CLI fixture: version %d, rows %q, tuple %q", version, rows, tuple)
	}
	return version, tuple
}

type conflictCLIInput struct {
	sql         string
	description string
	review      bool
}

func conflictCLICases() []conflictCLIInput {
	const head = "INSERT INTO app.items VALUES (1, 'sample-value') ON CONFLICT "
	const selectRow = head + "(id) DO SELECT"
	const insert = "INSERT INTO app.items VALUES (2, 'sample-value') ON CONFLICT (id) DO SELECT"
	const start = "ON CONFLICT DO SELECT can insert a new row. On conflict, it requests "
	cases := []conflictCLIInput{
		{selectRow, "", true},
		{head + "DO SELECT RETURNING id", "", true},
		{selectRow + " FOR NO UPDATE RETURNING id", "", true},
		{selectRow + " FOR KEY UPDATE RETURNING id", "", true},
		{selectRow + " FOR SHARE FOR UPDATE RETURNING id", "", true},
		{head + "(id) DO NOTHING RETURNING id", "", false},
		{"SELECT 'ON CONFLICT (id) DO SELECT FOR SHARE RETURNING id'", "", false},
	}
	locks := []string{"", "FOR KEY SHARE", "FOR SHARE", "FOR NO KEY UPDATE", "FOR UPDATE"}
	for _, lock := range locks {
		request := lock
		where := " WHERE can suppress the returned row while the row stays locked."
		if lock == "" {
			request = "no explicit row lock"
			where = " WHERE can suppress the returned row."
		}
		desc := start + request + "."
		plain := insert + " " + lock + " RETURNING id, v;"
		filtered := selectRow + " " + lock + " WHERE items.id > 2 RETURNING id, v;"
		cases = append(cases, conflictCLIInput{plain, desc, true},
			conflictCLIInput{filtered, desc + where, true})
	}
	return cases
}

func checkConflictCLI(t *testing.T, env map[string]string, version int, input conflictCLIInput) {
	t.Helper()
	file := writeMigration(t, "\n"+input.sql)
	if !sqlast.Available() || version < 190000 {
		input.description = ""
	}
	for _, format := range []string{"json", "github", "sarif"} {
		code, out, errOut := runLint(t, env, "--format", format, "--file", file)
		if code < 0 || code > 2 || errOut != "" || out == "" || (input.review && code != 1) {
			t.Errorf("%s for %q: exit %d, stdout %d bytes, stderr %d bytes",
				format, input.sql, code, len(out), len(errOut))
			continue
		}
		if strings.Contains(out, "sample-value") || (format != "json" &&
			(strings.Contains(out, "INSERT INTO app.items") || strings.Contains(out, "VALUES ("))) {
			t.Errorf("%s included input SQL for %q", format, input.sql)
		}
		if input.description == "" && (strings.Contains(out, conflictCLIRule) ||
			strings.Contains(out, "DO SELECT can insert") ||
			strings.Contains(out, conflictCLIAdvice)) {
			t.Errorf("%s made a conflict claim for %q on %d", format, input.sql, version)
		}
		if format == "json" {
			checkConflictJSON(t, out, file, version, input)
		} else if input.description != "" {
			var message string
			if format == "github" {
				message = conflictGitHubMessage(t, out, file)
			} else {
				message = conflictSARIFMessage(t, out, file)
			}
			prefix := "review: " + input.description + " (lock ROW EXCLUSIVE, table app.items, "
			if !strings.HasPrefix(message, prefix) ||
				strings.Contains(message, "Guarded rewrite:") ||
				!strings.HasSuffix(message, "). Safer: "+conflictCLIAdvice+".") {
				t.Errorf("%s for %q: expected %q and guidance, got %q",
					format, input.sql, prefix, message)
			}
		}
	}
}

func checkConflictJSON(t *testing.T, out, file string, version int, input conflictCLIInput) {
	t.Helper()
	var got struct {
		File string `json:"file"`
		migration.Report
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Errorf("decode CLI JSON: %v", err)
		return
	}
	if got.File != file || got.Static || got.PGVersion != version || len(got.Statements) != 1 {
		t.Errorf("expected one connected review on %d: %+v", version, got)
		return
	}
	st := got.Statements[0]
	if !input.review {
		return // Ordinary SQL keeps its own verdict. Only the new advice is excluded.
	}
	if got.Verdict != "review" || st.Verdict != "review" || st.Line != 2 ||
		st.GuardedRewrite != "" || st.LockTimeoutMissing || len(st.Annotations) != 0 {
		t.Errorf("expected review on line 2 without a rewrite or annotation: %+v", got)
	}
	if input.description == "" {
		if st.Status != migration.StatementUnrecognized || len(st.Hazards) != 0 {
			t.Errorf("expected unsupported SQL to require review: %+v", st)
		}
		return
	}
	if st.Status != migration.StatementKnown || len(st.Hazards) != 1 {
		t.Errorf("expected one conflict hazard for %q: %+v", input.sql, st)
		return
	}
	h := st.Hazards[0]
	if h.RuleID != conflictCLIRule || h.Table != "app.items" || h.LockLevel != "ROW EXCLUSIVE" ||
		h.Verdict != "review" || !h.SizeKnown || h.LiveRows != 1 || h.RequiresRewrite ||
		h.Description != input.description || h.SafeAlternative != conflictCLIAdvice {
		t.Errorf("unexpected JSON hazard for %q: %+v", input.sql, h)
	}
}

func conflictGitHubMessage(t *testing.T, out, file string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	start := "::warning file=" + githubEscape(filepath.ToSlash(file), true)
	finding := start + ",line=2,title=pg_sage " + conflictCLIRule + "::"
	if len(lines) != 2 || !strings.HasPrefix(lines[0], finding) ||
		!strings.HasPrefix(lines[1], start+"::pg_sage migration review: review (1 statements,") {
		t.Errorf("expected one conflict warning on line 2 and one summary: %q", out)
		return ""
	}
	return strings.TrimPrefix(lines[0], finding)
}

func conflictSARIFMessage(t *testing.T, out, file string) string {
	t.Helper()
	var log sarifLog
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Errorf("decode SARIF: %v", err)
		return ""
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 {
		t.Errorf("expected one SARIF 2.1.0 run: %+v", log)
		return ""
	}
	run := log.Runs[0]
	rules := run.Tool.Driver.Rules
	if len(rules) != 1 || rules[0].ID != conflictCLIRule || len(run.Results) != 1 {
		t.Errorf("expected one declared conflict rule and one finding: %+v", run)
		return ""
	}
	result := run.Results[0]
	if result.RuleID != conflictCLIRule || result.Level != "warning" || len(result.Locations) != 1 {
		t.Errorf("expected one conflict warning and one location: %+v", result)
		return ""
	}
	loc := result.Locations[0].PhysicalLocation
	if loc.ArtifactLocation.URI != filepath.ToSlash(file) || loc.Region.StartLine != 2 {
		t.Errorf("wrong SARIF location: %+v", loc)
	}
	return result.Message.Text
}
