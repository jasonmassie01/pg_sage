package api

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
)

func TestLintChecksSessionBeforeReview(t *testing.T) {
	src := &dbAuthzSource{grants: map[int]map[string]string{7: {"stage": auth.RoleViewer}}}
	ctx := context.WithValue(t.Context(), databaseAuthzKey, &databaseAuthz{grants: src})
	ctx = context.WithValue(ctx, userContextKey, &auth.User{ID: 7, Role: auth.RoleOperator})
	d := migrationLintDeps{resolve: func(string) (string, error) { return "prod", nil }}
	for _, req := range []migrationLintRequest{{}, {Database: "prod"}, {Database: "prod", Static: true}} {
		if got, err := d.reviewDatabase(ctx, req); !errors.Is(err, errLintUnknownDatabase) || got != "" {
			t.Fatalf("ungranted review %v: got %q %v", req, got, err)
		}
	}
	for _, req := range []migrationLintRequest{{Database: "stage"}, {Static: true}} {
		if got, err := d.reviewDatabase(ctx, req); err != nil || got != req.Database {
			t.Fatal(got, err)
		}
	}
	src.err = errors.New("grant store down")
	_, err := d.reviewDatabase(ctx, migrationLintRequest{Database: "stage"})
	if err == nil || lintDatabaseStatus(err) != 503 {
		t.Fatalf("grant failure = %v", err)
	}
}
