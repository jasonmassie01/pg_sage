// Package producerproof checks real renderer output against the action registry.
// Tests only. A match here never authorizes a change.
package producerproof

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/extstats"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

func Check(t *testing.T, kind, sql, undo string) {
	t.Helper()
	if err := check(kind, sql, undo); err != nil {
		t.Fatal(err)
	}
}
func check(kind, sql, undo string) error {
	if kind == executor.ActionTypeReplaceIndex {
		if _, err := executor.ParseIndexReplace(sql, undo); err != nil {
			return fmt.Errorf("replacement: %w", err)
		}
	} else if err := executor.ValidateExecutorSQL(sql); err != nil {
		return fmt.Errorf("%s: rejected: %v", kind, err)
	}
	got := executor.ActionTypeForSQL(sql)
	if got != kind || kind == "" {
		return fmt.Errorf("statement classified as %q, want %q", got, kind)
	}
	if _, ok := executor.ContractForActionType(kind); !ok {
		return fmt.Errorf("missing contract for %s", kind)
	}
	a, ok := permission.ForChange(kind, permission.StatementFacts(kind, sql))
	if !ok || a.Purpose != permission.Change || a.Kind == "" {
		return fmt.Errorf("permission: %+v (%v)", a, ok)
	}
	switch kind {
	case "analyze_table":
		if !executor.SingleAnalyze(sql) {
			return fmt.Errorf("unadmittable refresh %s", sql)
		}
		return nil
	case "vacuum_table", "reindex_concurrently", "cancel_backend", "terminate_backend":
		return nil
	case "create_index_concurrently":
		if !recommendation.InverseDropsCreatedIndex(sql, undo) {
			return fmt.Errorf("inverse loses target")
		}
	case "drop_unused_index":
		undo = recommendation.CanonicalInverse(sql, undo)
		if !recommendation.InverseDropsCreatedIndex(undo, sql) {
			return fmt.Errorf("restore loses target")
		}
	case "create_statistics":
		s, err := extstats.ParseCreate(sql)
		if err != nil || !extstats.Undoes(s, undo) {
			return fmt.Errorf("wrong statistics inverse: %v", err)
		}
	}
	if strings.TrimSpace(undo) == "" || undo == sql {
		return fmt.Errorf("%s needs a distinct undo", kind)
	}
	return nil
}
