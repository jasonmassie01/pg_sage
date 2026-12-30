package migration

import (
	"context"
	"fmt"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/migration/validation"
)

// ValidationReview is a catalog observation, never a claim about the rows.
// Proof ties a separate proposal to the same pending constraint.
type ValidationReview struct {
	State  string `json:"state"`
	Target string `json:"target"`
	Column string `json:"column,omitempty"`
	Bytes  int64  `json:"bytes"`
	Proof  string `json:"proof,omitempty"`
}

func reviewValidation(ctx context.Context, q catalogread.Querier, sql string, rep *Report) error {
	if q == nil || len(rep.Statements) != 1 || rep.InputWarning != "" {
		return nil
	}
	st := &rep.Statements[0]
	if st.Status != StatementKnown || len(st.Hazards) != 1 ||
		st.Hazards[0].RuleID != "ddl_validate_constraint" {
		return nil
	}
	t, ok := validation.Parse(sql)
	if !ok {
		return nil
	}
	p := validation.Proof{State: "unsupported"}
	major := serverMajor(rep.PGVersion)
	if major == 18 || major == 19 {
		live, err := validation.Inspect(ctx, q, t)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCatalogUnavailable, err)
		}
		if live.Major == major || live.State == "missing" {
			p = live
		}
	}
	st.Validation = &ValidationReview{
		Target: t.SQL(), State: p.State, Bytes: p.Bytes, Proof: p.Digest(),
	}
	if p.State != "unsupported" && p.State != "missing" {
		st.Validation.Column = p.Column
	}
	st.Note = joinNote(st.Note, validationNote(p))
	return nil
}

func validationNote(p validation.Proof) string {
	switch p.State {
	case "pending":
		return fmt.Sprintf("New writes require non-NULL %q, but older rows still need checking.",
			p.Column)
	case "validated":
		return fmt.Sprintf("PostgreSQL has already verified %q is never NULL.", p.Column)
	case "missing":
		return "The named constraint was not found on this table. Check both names."
	case "too_large":
		return "The heap exceeds the 16 MiB validation limit. Rehearse the scan on a copy."
	default:
		return "Automatic validation needs an enforced NOT NULL on a plain PostgreSQL 18 or 19 table."
	}
}
