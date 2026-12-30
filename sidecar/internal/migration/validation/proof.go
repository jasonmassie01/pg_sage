// Package validation binds a named NOT NULL check to a catalog identity.
// It has no write path. Lint, proposal and the executor read the same facts.
package validation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const maxHeapBytes = 16 << 20

var simpleName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]{0,62}$`)

type Target struct{ Schema, Table, Constraint string }

func (t Target) valid() bool {
	return simpleName.MatchString(t.Schema) && simpleName.MatchString(t.Table) &&
		simpleName.MatchString(t.Constraint) && !strings.HasPrefix(t.Schema, "pg_") &&
		t.Schema != "sage" && t.Schema != "information_schema"
}

func (t Target) Relation() string {
	return pgx.Identifier{t.Schema, t.Table}.Sanitize()
}

func (t Target) SQL() string {
	return "ALTER TABLE " + t.Relation() + " VALIDATE CONSTRAINT " +
		pgx.Identifier{t.Constraint}.Sanitize()
}

// Identity omits bytes and row estimates. A table may still receive writes.
type Identity struct {
	Target
	Major                                                 int
	System                                                string
	Database, Namespace, RelationOID, File, ConstraintOID uint32
	Column                                                string
	Number                                                int16
	Type                                                  uint32
}

type Proof struct {
	Identity
	State string
	Bytes int64
}

func (p Proof) bound() bool {
	return p.Target.valid() && simpleName.MatchString(p.Column) &&
		(p.Major == 18 || p.Major == 19) && p.System != "" && p.Database != 0 && p.Namespace != 0 &&
		p.RelationOID != 0 && p.File != 0 && p.ConstraintOID != 0 && p.Number > 0 && p.Type != 0
}

func (p Proof) Pending() bool {
	return p.State == "pending" && p.Bytes >= 0 && p.Bytes <= maxHeapBytes && p.bound()
}

// Digest is a stale-review check. The owner still has to approve the queued change.
func (p Proof) Digest() string {
	if !p.Pending() {
		return ""
	}
	b, err := json.Marshal(p.Identity)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (p Proof) VerifiedFrom(before Proof) bool {
	return before.Pending() && p.State == "validated" && p.Identity == before.Identity
}

// Inspect is a single catalog read. The executor calls it again under the
// table lock and after the validation, before committing the transaction.
func Inspect(ctx context.Context, q catalogread.Querier, t Target) (Proof, error) {
	if q == nil || !t.valid() {
		return Proof{}, errors.New("validation needs a catalog and a qualified target")
	}
	var p Proof
	p.Target = t
	var supported, valid bool
	err := q.QueryRow(ctx, inspectSQL, t.Schema, t.Table, t.Constraint).Scan(
		&p.Major, &p.System, &p.Database, &p.Namespace, &p.RelationOID, &p.File, &p.ConstraintOID,
		&p.Column, &p.Number, &p.Type, &p.Bytes, &supported, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proof{Identity: Identity{Target: t}, State: "missing"}, nil
	}
	if err != nil {
		return Proof{}, fmt.Errorf("read the named constraint: %w", err)
	}
	switch {
	case p.Major < 18 || p.Major > 19:
		p.State = "unsupported"
	case p.ConstraintOID == 0:
		p.State = "missing"
	case !supported || !p.bound() || p.Bytes < 0:
		p.State = "unsupported"
	case valid:
		p.State = "validated"
	case p.Bytes > maxHeapBytes:
		p.State = "too_large"
	default:
		p.State = "pending"
	}
	return p, nil
}
