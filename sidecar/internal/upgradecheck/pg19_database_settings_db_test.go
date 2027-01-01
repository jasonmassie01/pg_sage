package upgradecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const (
	db19Mode    = "standard_conforming_strings"
	db19Warning = "escape_string_warning"
	db19Routine = "public.string_probe(integer)"
	db19AlterFn = "ALTER FUNCTION " + db19Routine + " "
)

type db19Issue struct {
	name, value, source, object string
}

// Keep the transitions serial. All observations concern the same disposable
// database and the same uncalled routine. Monitor concurrency is a separate case.
func TestPG19DatabaseSettings(t *testing.T) {
	d := newDB(t, "")
	if d.major == 19 {
		db19Refusal(t, d)
		return
	}
	if d.major < 14 || d.major > 18 {
		t.Fatalf("settings fixture expects PostgreSQL 14 through 19, got %d", d.major)
	}
	d.exec(t, `CREATE FUNCTION public.string_probe(integer) RETURNS integer
		LANGUAGE sql SET search_path TO pg_catalog, unrelated_path_19
		AS $$ SELECT $1 /* unrelated_body_19 */ $$`)
	db19Check(t, d, false)

	alter := "ALTER DATABASE " + pgx.Identifier{d.name}.Sanitize() + " "
	routine := db19Issue{db19Mode, "off", "routine", db19Routine}
	database := db19Issue{db19Mode, "off", "database", d.name}
	d.exec(t, db19AlterFn+"SET standard_conforming_strings TO off")
	db19Check(t, d, false, routine)
	d.exec(t, alter+"SET standard_conforming_strings TO off")
	db19BeforeReconnect(t, d, routine, database)
	db19Visible(t, d, db19Mode, "off")
	db19Check(t, d, false, routine, database)

	d.exec(t, db19AlterFn+"SET standard_conforming_strings TO on")
	db19Check(t, d, false, database)
	d.exec(t, db19AlterFn+"SET escape_string_warning TO on")
	warning := db19Issue{db19Warning, "on", "routine", db19Routine}
	db19Check(t, d, false, database, warning)
	if d.major < 18 {
		db19EarlierTarget(t, d)
	}
	d.exec(t, db19AlterFn+"RESET escape_string_warning",
		alter+"SET standard_conforming_strings TO on")
	db19Visible(t, d, db19Mode, "on")
	db19Check(t, d, true)
	d.exec(t, alter+"RESET standard_conforming_strings",
		db19AlterFn+"RESET standard_conforming_strings")
	d.pool.Reset()
	db19Check(t, d, false)
	db19WarningChanges(t, d, alter)
}

// The stored default is already unsafe while the very session evaluating
// readiness still sees the original value. Check the run's own snapshot.
func db19BeforeReconnect(t *testing.T, d liveDB, routine, database db19Issue) {
	t.Helper()
	target := Target{Major: 19, Method: PGUpgrade}
	var mode string
	var readErr error
	opts := Options{inTx: func(ctx context.Context, tx pgx.Tx) {
		readErr = tx.QueryRow(ctx, "SHOW standard_conforming_strings").Scan(&mode)
	}}
	rep, err := Run(d.ctx, d.pool, target, opts)
	if err != nil || readErr != nil || mode != "on" {
		t.Fatalf("before reconnect: run %v, string mode %q, err %v, want on", err, mode, readErr)
	}
	u := mustCheck(t, rep, "U6")
	if u.Status != Block || u.Total != 2 || len(u.Rows) != 2 {
		t.Fatalf("expected both stored sources before reconnect, got %+v", u)
	}
	db19Evidence(t, u, routine)
	db19Evidence(t, u, database)
	db19Check(t, d, false, routine, database)
}

func db19WarningChanges(t *testing.T, d liveDB, alter string) {
	t.Helper()
	routine := db19Issue{db19Warning, "on", "routine", db19Routine}
	database := db19Issue{db19Warning, "on", "database", d.name}
	d.exec(t, db19AlterFn+"SET escape_string_warning TO on")
	db19Check(t, d, false, routine)
	d.exec(t, alter+"SET escape_string_warning TO on")
	db19Visible(t, d, db19Warning, "on")
	db19Check(t, d, false, database, routine)
	d.exec(t, db19AlterFn+"RESET escape_string_warning")
	db19Check(t, d, false, database)

	d.exec(t, db19AlterFn+"SET escape_string_warning TO off",
		alter+"SET escape_string_warning TO off")
	routine.value, database.value = "off", "off"
	db19Visible(t, d, db19Warning, "off")
	db19Check(t, d, false, database, routine)
	d.exec(t, alter+"RESET escape_string_warning")
	d.pool.Reset()
	db19Check(t, d, false, routine)
	d.exec(t, db19AlterFn+"RESET escape_string_warning")
	db19Check(t, d, false)
}

// ALTER DATABASE affects new sessions. Confirm that the default is in use,
// including when its value happens to equal the built-in default.
func db19Visible(t *testing.T, d liveDB, name, want string) {
	t.Helper()
	d.pool.Reset()
	var value, source string
	const query = "SELECT setting, source FROM pg_catalog.pg_settings WHERE name = $1"
	if err := d.pool.QueryRow(d.ctx, query, name).Scan(&value, &source); err != nil {
		t.Fatalf("read effective %s: %v", name, err)
	}
	if value != want || source != "database" {
		t.Fatalf("%s = %q from %q, want %q from database", name, value, source, want)
	}
}

func db19Check(t *testing.T, d liveDB, allowUnknown bool, want ...db19Issue) {
	t.Helper()
	target := Target{Major: 19, Method: PGUpgrade}
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatalf("PG%d to 19 with %v: %v", d.major, want, err)
	}
	if rep.Database != d.name || rep.SourceMajor != d.major || rep.Target != target {
		t.Fatalf("wrong report for %s on PG%d: %s PG%d to %+v",
			d.name, d.major, rep.Database, rep.SourceMajor, rep.Target)
	}
	u := mustCheck(t, rep, "U6")
	status := Pass
	if len(want) > 0 {
		status = Block
	} else if allowUnknown && u.Status == Unknown && u.SQLState == "" &&
		strings.Contains(u.Reason, db19Mode) {
		status = Unknown
	}
	if u.Status != status || u.Total != len(want) || len(u.Rows) != len(want) {
		t.Fatalf("U6 = %s, total %d, rows %d, want %s with %v",
			u.Status, u.Total, len(u.Rows), status, want)
	}
	for _, issue := range want {
		db19Evidence(t, u, issue)
	}
	b, err := BuildBrief(d.ctx, d.pool, Target{}, BriefOptions{})
	if err != nil {
		t.Fatalf("default brief with %v: %v", want, err)
	}
	db19Brief(t, d, b, u)
	data, err := json.Marshal([]any{rep, b})
	if err != nil {
		t.Fatalf("encode report and brief: %v", err)
	}
	for _, marker := range []string{"unrelated_path_19", "unrelated_body_19"} {
		if bytes.Contains(data, []byte(marker)) {
			t.Fatalf("report or brief included unrelated routine text %q", marker)
		}
	}
}

func db19Evidence(t *testing.T, u Check, want db19Issue) {
	t.Helper()
	if !strings.Contains(u.Reason, want.name) || !strings.Contains(u.Reason, PGUpgrade) {
		t.Fatalf("U6 reason must name %s and %s", want.name, PGUpgrade)
	}
	for _, r := range u.Rows {
		got := db19Issue{r["name"], r["setting"], r["source"], r["object"]}
		if got != want {
			continue
		}
		words := strings.FieldsFunc(strings.ToLower(r["change"]), func(ch rune) bool {
			return !unicode.IsLetter(ch) && !unicode.IsDigit(ch)
		})
		hint := "removed"
		if want.name == db19Mode {
			hint = "on"
		}
		for _, term := range []string{"19", "reset", hint} {
			if !slices.Contains(words, term) {
				t.Fatalf("U6 advice for %+v lacks %q", want, term)
			}
		}
		return
	}
	t.Fatalf("U6 lacks evidence for %+v", want)
}

func db19Brief(t *testing.T, d liveDB, b Brief, u Check) {
	t.Helper()
	if b.Database != d.name || b.Source.Major != d.major ||
		b.Target.Major != 19 || b.Method != PGUpgrade {
		t.Fatalf("wrong default brief: %s PG%d to %d via %q",
			b.Database, b.Source.Major, b.Target.Major, b.Method)
	}
	count := 0
	for _, item := range b.Blockers.Items {
		if item.Check != "U6" {
			continue
		}
		count++
		if item.Total != u.Total || item.Reason != u.Reason || item.Title != u.Title {
			t.Fatalf("default brief lost U6 details for %d settings", u.Total)
		}
	}
	want := 0
	if u.Status == Block {
		want = 1
		if b.Blockers.Summary == "" || b.Blockers.Summary == NoBlockersFound {
			t.Fatal("default brief summary omitted a U6 blocker")
		}
	}
	unknown := slices.Contains(b.Blockers.Unknown, "U6")
	if count != want || unknown != (u.Status == Unknown) {
		t.Fatalf("brief lists %d U6 blockers, unknown=%t for U6 status %s",
			count, unknown, u.Status)
	}
}

func db19EarlierTarget(t *testing.T, d liveDB) {
	t.Helper()
	rep, err := Run(d.ctx, d.pool, Target{Major: 18}, Options{})
	if err != nil {
		t.Fatalf("PG%d to 18: %v", d.major, err)
	}
	u := mustCheck(t, rep, "U6")
	if rep.Target.Major != 18 || u.Status != Pass || u.Total != 0 || len(u.Rows) != 0 {
		t.Fatalf("PG%d to 18: U6 = %s with %d rows, want pass with none",
			d.major, u.Status, u.Total)
	}
}

func db19Refusal(t *testing.T, d liveDB) {
	t.Helper()
	target := Target{Major: 19, Method: PGUpgrade}
	if err := target.ValidateStatic(); err != nil {
		t.Fatalf("PG19 must be a known target before testing same-major refusal: %v", err)
	}
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if !errors.Is(err, ErrInvalidTarget) || len(rep.Checks) != 0 || rep.Database != "" {
		t.Fatalf("PG19 to 19: %d checks, err %v, want invalid target and no report",
			len(rep.Checks), err)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
	if !errors.Is(err, ErrInvalidTarget) || b.Database != "" || len(b.Checklist) != 0 {
		t.Fatalf("PG19 to 19: %d steps, err %v, want invalid target and no brief",
			len(b.Checklist), err)
	}
}
