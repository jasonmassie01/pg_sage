package schema

import (
	"strings"
	"testing"
	"time"
)

// Full classification is still authoritative on a new or untrusted catalog.
// For a sealed catalog the replay must retain exactly the same ordered bytes.
func fullyClassifiedReplay(step migrationStep) string {
	var keep []string
	data := false
	for _, s := range classifyStep(step.sql) {
		switch {
		case s.shape == shapeSetting:
			keep = append(keep, s.sql)
		case isDataStatement(s.sql):
			keep = append(keep, s.sql)
			data = true
		}
	}
	if !data {
		return ""
	}
	return strings.Join(keep, ";")
}

func TestSealedReplayMatchesEveryRegisteredStep(t *testing.T) {
	steps := migrationSteps()
	expected := make([]string, len(steps))
	start := time.Now()
	for i, step := range steps {
		expected[i] = fullyClassifiedReplay(step)
	}
	baseline := time.Since(start)
	start = time.Now()
	active := 0
	for i, step := range steps {
		got := dataStatements(step)
		if got != expected[i] {
			t.Errorf("%s replay differs from the full catalog classifier", step.name)
		}
		if got != "" {
			active++
		}
	}
	if active == 0 || active == len(steps) {
		t.Fatalf("expected both DDL only and data steps, %d of %d", active, len(steps))
	}
	t.Logf("registered %d, replayed %d, full classification %s, sealed replay %s",
		len(steps), active, baseline, time.Since(start))
}

// Check mixed syntax concurrently so no replay can accidentally share a plan
// by ledger name, including two builds or two tests with divergent step text.
func TestSealedReplayPreservesStatements(t *testing.T) {
	for name, sql := range map[string]string{
		"empty":    "",
		"comment":  "/* UPDATE sage.t SET bad=1; */ -- WITH DELETE",
		"ddl":      "ALTER TABLE sage.t ADD COLUMN IF NOT EXISTS col int",
		"settings": "sEt LOCAL lock_timeout = '2s'; SET search_path TO sage",
		"mixed": "SET LOCAL work_mem='4MB'; CREATE TABLE sage.t(x text);" +
			"/* comment /* nested */ */ uPDaTe/* c */sage.t SET x=';'; -- next\n" +
			"DeLeTe FROM sage.t WHERE false",
		"body":    "dO $b$ BEGIN INSERT INTO sage.t SELECT 'a;b'; END $b$;",
		"blocked": "DO $$ BEGIN LOCK TABLE sage.t; UPDATE sage.t SET x=3; END $$",
		"cte":     "-- preceding\n  WiTh x AS (SELECT 1) INSERT INTO sage.t SELECT * FROM x",
		"invalid": "WITH; INSERT/**/INTO; SET /* no ending",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := migrationStep{name: "same", sql: sql}
			if got, want := dataStatements(step), fullyClassifiedReplay(step); got != want {
				t.Fatalf("sealed replay = %q, want %q", got, want)
			}
		})
	}
}
