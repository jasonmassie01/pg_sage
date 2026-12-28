package migration

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReader19VersionForms(t *testing.T) {
	t.Parallel()
	for from, to := range map[int]int{14: 140000, 18: 180000, 19: 190000,
		140000: 140000, 189999: 189999, 190000: 190000, 190021: 190021, 199999: 199999} {
		got, err := NormalizePGVersion(from)
		if err != nil || got != to {
			t.Errorf("%d normalized to %d, %v, want %d", from, got, err, to)
		}
	}
	for _, n := range []int{-1, 0, 13, 20, 190, 130000, 139999, 200000, 123456789} {
		_, err := NormalizePGVersion(n)
		if !errors.Is(err, ErrInvalidMigration) || !strings.Contains(err.Error(), "199999") {
			t.Errorf("%d should be outside supported versions: %v", n, err)
		}
	}
}

func TestReader19StaticAlwaysReviewsWrites(t *testing.T) {
	t.Parallel()
	const sql = "REPACK (CONCURRENTLY) app.t;" +
		"INSERT INTO app.t(id) VALUES(1) ON CONFLICT(id) DO SELECT RETURNING id;"
	for _, ver := range []int{14, 17, 18, 19, 190003} {
		r, err := Review(context.Background(), nil, sql, ReviewOptions{Static: true, PGVersion: ver})
		if err != nil || len(r.Statements) != 2 || !r.Static || r.ExitCode() == 0 {
			t.Errorf("v%d review %+v %v", ver, r, err)
			continue
		}
		for _, s := range r.Statements {
			if s.Verdict == VerdictSafe || s.GuardedRewrite != "" {
				t.Errorf("never approve or replay %q: %+v", s.Statement, s)
			}
			if !parserAvailable || serverMajor(ver) < 19 {
				if s.Status != StatementUnrecognized {
					t.Errorf("v%d cannot claim a complete parse of %s", ver, s.Statement)
				}
			}
		}
	}
}
