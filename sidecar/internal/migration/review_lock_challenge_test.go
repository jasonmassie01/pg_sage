package migration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// The review harness runs the same tests in parallel builds with and without the
// native parser. The SQL scanner has no shared state. Client timing lives in the lab.
func TestGuardCaseLineEndings(t *testing.T) {
	t.Parallel()
	for _, eol := range []string{"\r", "\r\n", "\n"} {
		sql := "CREATE TABLE scratch(id int); -- migration" + eol +
			"ALTER TABLE app.orders ADD c int;"
		r := mustReview(t, nil, sql, ReviewOptions{})
		if len(r.Statements) != 2 || r.ExitCode() == 0 {
			t.Errorf("lost ALTER TABLE after %q: %+v", eol, r)
			continue
		}
		s := r.Statements[1]
		if s.Line != 2 || !s.LockTimeoutMissing || s.Verdict != VerdictReview {
			t.Errorf("second line is a locking change after %q: %+v", eol, s)
		}
	}
}

func TestGuardCaseChangesToWait(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		change  string
		missing bool
	}{
		{`RESET"lock_timeout";`, true},
		{`SET"lock_timeout"=0;`, true},
		{`SET LOCAL"lock_timeout"=0;`, true},
		{`DO $$BEGIN SET lock_timeout=0; END$$;`, true},
		{`CALL app.configure();`, true},
		{`SELECT pg_catalog.set_config('lock_timeout','0',false);`, true},
		{`SET"lock_timeout"='100ms';`, false},
		{`ALTER TABLE app.t ADD set_config_note int;`, false},
		{`ALTER TABLE app."set_config" ADD x int;`, false},
	} {
		sql := "BEGIN; SET lock_timeout=100; " + tt.change +
			"ALTER TABLE app.t ADD c int;"
		r := mustReview(t, nil, sql, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if s.LockTimeoutMissing != tt.missing || s.Verdict == VerdictSafe {
			t.Errorf("after %s missing = %t, want %t", tt.change, s.LockTimeoutMissing, tt.missing)
		}
	}
}

func TestGuardCaseFoldedLiterals(t *testing.T) {
	t.Parallel()
	for _, join := range []string{"\n", " -- continuation\r", "\r\n"} {
		sql := `ALTER TABLE app.t ADD note text DEFAULT E'prefix'` +
			join + `'can\'t SAMPLE_TEXT';`
		r := mustReview(t, nil, sql, ReviewOptions{})
		buf, err := json.Marshal(r)
		if err != nil || strings.Contains(string(buf), "SAMPLE_TEXT") ||
			strings.Contains(sanitizeDDL(sql), "SAMPLE_TEXT") ||
			len(r.Statements) != 1 || r.Statements[0].GuardedRewrite != "" {
			t.Errorf("continued escape literal mishandled for %q", join)
		}
	}
	bad := `ALTER TABLE app.t ADD "unfinished text DEFAULT 'SAMPLE_TEXT';`
	r := mustReview(t, nil, bad, ReviewOptions{})
	buf, err := json.Marshal(r)
	if err != nil || r.ExitCode() == 0 || strings.Contains(string(buf), "SAMPLE_TEXT") ||
		strings.Contains(sanitizeDDL(bad), "SAMPLE_TEXT") {
		t.Error("unclosed name must leave the input unknown with no literal text")
	}
}

func TestGuardCaseQuotedRewrite(t *testing.T) {
	t.Parallel()
	const name = `"customer add day totals"`
	const table = `ALTER TABLE ` + name
	for _, tt := range []struct{ sql, want string }{
		{table + ` ADD COLUMN c int NOT NULL`, table + ` ADD COLUMN c int;`},
		{table + ` ADD COLUMN c int DEFAULT random()`, table + ` ADD COLUMN c int;`},
		{`ALTER TABLE "old alter a set not null" ALTER c SET NOT NULL`,
			`ALTER TABLE "old alter a set not null" ADD CONSTRAINT c_not_null`},
		{`ALTER TABLE "a add constraint b check" ADD CONSTRAINT ck CHECK (c>0)`,
			`ALTER TABLE "a add constraint b check" VALIDATE CONSTRAINT ck;`},
	} {
		r := mustReview(t, nil, tt.sql, ReviewOptions{})
		s := r.Statements[0]
		if !strings.Contains(s.GuardedRewrite, tt.want) {
			t.Errorf("guard should include %q, got %q", tt.want, s.GuardedRewrite)
		}
	}
}

func TestGuardCaseMixedLock(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"ALTER TABLE app.t ADD c int, ADD FOREIGN KEY (id) REFERENCES app.p(id)",
		"ALTER TABLE app.t ADD FOREIGN KEY (id) REFERENCES app.p(id), ADD c int",
		"ALTER TABLE app.t ADD c int, ADD qty app.qty",
		"ALTER TABLE app.t ADD qty app.qty, ADD c int",
	} {
		for _, variant := range []statementClassifier{regexStatement, defaultStatementClassifier()} {
			st := classifyText(sql, 180000, variant).Statements[0]
			if len(st.Classifications) < 2 || st.Classifications[0].LockLevel != "ACCESS EXCLUSIVE" ||
				!hasRule(st.Classifications, lockTimeoutRuleID) {
				t.Errorf("missing exclusive lock in %s: %+v", sql, st)
			}
			if strings.Contains(sql, "app.qty") && st.Status != StatementUnrecognized {
				t.Errorf("incomplete type evidence for %q reported as known", sql)
			}
		}
	}
}

func TestGuardCasePerStatement(t *testing.T) {
	cfg := &config.MigrationConfig{Enabled: true}
	adv := NewAdvisor(nil, cfg, 180000, "shop", func(string, string, ...any) {}, nil)
	const low = "ALTER TABLE app.t ADD c int;"
	const high = "VACUUM FULL app.u;"
	const bound = "SET lock_timeout=10;"
	for _, tt := range []struct {
		sql  string
		want bool
	}{
		{low + bound + high, false},
		{high + bound + low, true},
		{bound + high + "RESET ALL;" + low, false},
		{high + low, true},
	} {
		inc, risk, err := adv.AnalyzeRisk(context.Background(), tt.sql)
		if err != nil || inc == nil || risk == nil || risk.TableName != "u" {
			t.Fatalf("missing winning statement: %+v, %v", risk, err)
		}
		found := false
		for _, link := range inc.CausalChain {
			found = found || link.Signal == lockTimeoutRuleID
		}
		if found != tt.want {
			t.Errorf("%s missing bound on u = %t, want %t", tt.sql, found, tt.want)
		}
	}
}

func TestGuardCaseCatalogScope(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	for _, prefix := range []string{
		"SET search_path = elsewhere;",
		"SET LOCAL search_path TO elsewhere;",
		"SELECT set_config('search_path', 'elsewhere', false);",
	} {
		r, err := Review(ctx, q, prefix+"ALTER TABLE t ADD x int", ReviewOptions{})
		if !errors.Is(err, ErrCatalogUnavailable) || !strings.Contains(err.Error(), "schema") ||
			r.Verdict == VerdictSafe || len(r.Statements) < 2 ||
			len(r.Statements[1].Hazards) == 0 || r.Statements[1].Hazards[0].SizeKnown {
			t.Errorf("%s cannot reuse the reviewer's namespace: %+v, %v", prefix, r, err)
		}
		ok, err := Review(ctx, q, prefix+"ALTER TABLE review_db.t ADD x int", ReviewOptions{})
		if err != nil || ok.Statements[1].Hazards[0].LiveRows != 20000 ||
			ok.Statements[1].Verdict != VerdictRisky {
			t.Errorf("%s explicit schema should resolve: %+v, %v", prefix, ok, err)
		}
	}
}
