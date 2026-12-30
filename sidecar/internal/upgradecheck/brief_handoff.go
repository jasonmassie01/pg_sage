package upgradecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// SavedChecklists offers the original choices without carrying an earlier
// readiness verdict into a new deployment.
type SavedChecklists struct {
	Database  string              `json:"database"`
	Current   int                 `json:"current_major"`
	Newest    int                 `json:"newest_major"`
	Method    string              `json:"method"`
	Peer      string              `json:"target_database"`
	Revisions []ChecklistRevision `json:"revisions"`
	More      bool                `json:"more"`
	Checklist []ChecklistStep     `json:"checklist,omitempty"`
}

// ChecklistRevision keeps bigserial IDs exact even in browser clients.
type ChecklistRevision struct {
	ID       int64     `json:"id,string"`
	StoredAt time.Time `json:"stored_at"`
	Source   int       `json:"source_major"`
	Target   int       `json:"target_major"`
	Hash     string    `json:"hash"`
}

const (
	checklistLimit    = 10
	maxSavedPlanBytes = 128 << 10
)

// ErrMissingChecklist is an explicit revision absent from this exact scope.
var ErrMissingChecklist = errors.New("no matching saved checklist")

// ReadChecklists lists recent matches, or loads only the requested revision.
// This is deliberately separate from the maintenance reader's fallback.
func ReadChecklists(ctx context.Context, pool *pgxpool.Pool, method, peer string, id int64) (
	result SavedChecklists, err error,
) {
	if pool == nil {
		return SavedChecklists{}, ErrNoPool
	}
	if method == "" || id < 0 {
		return SavedChecklists{}, ErrInvalidTarget
	}
	newest := DefaultTargetMajor(0)
	if err := (Target{Method: method, Major: newest}).ValidateStatic(); err != nil {
		return SavedChecklists{}, err
	}
	tx, err := catalogread.BeginSnapshot(ctx, pool, storeTag, DefaultStatementTimeout)
	if err != nil {
		return SavedChecklists{}, fmt.Errorf("open checklist history: %w", err)
	}
	defer func() {
		done, cancel := context.WithTimeout(context.Background(), DefaultStatementTimeout)
		defer cancel()
		if e := tx.Rollback(done); e != nil && !errors.Is(e, pgx.ErrTxClosed) {
			err = errors.Join(err, fmt.Errorf("close checklist history: %w", e))
			result = SavedChecklists{}
		}
	}()
	out := SavedChecklists{Method: method, Peer: peer, Newest: newest,
		Revisions: []ChecklistRevision{}}
	var version int
	if err := tx.QueryRow(ctx, sourceSQL).Scan(&version, &out.Database); err != nil {
		return SavedChecklists{}, fmt.Errorf("identify checklist database: %w", err)
	}
	out.Current = version / 10000
	if out.Database == "" || out.Current < 14 || out.Current > newest {
		return SavedChecklists{}, ErrInvalidTarget
	}
	if err := out.read(ctx, tx, id); err != nil {
		return SavedChecklists{}, err
	}
	if err := ctx.Err(); err != nil {
		return SavedChecklists{}, err
	}
	return out, nil
}

// List candidates by identity. Only opening the chosen revision verifies
// its full content and step order. A missing step must not hide a neighbor.
// As in briefHash, neither a rehearsal nor a moving share defines the plan.
const savedChecklistsSQL = storeTag + `WITH saved AS MATERIALIZED (
    SELECT id,built_at,hash,CASE WHEN $6::bigint=0 THEN
        pg_catalog.jsonb_build_object(
            'database', brief->'database', 'method', brief->'method',
            'target_database', brief->'target_database', 'hash', brief->'hash',
            'source', pg_catalog.jsonb_build_object('major', brief#>'{source,major}'),
            'target', pg_catalog.jsonb_build_object('major', brief#>'{target,major}'))
        ELSE brief - ARRAY['query_time_share','rehearsal'] END AS plan
    FROM sage.upgrade_briefs
    WHERE database=$1 AND target_major=$2 AND brief->>'method'=$3
      AND COALESCE(brief->>'target_database','')=$4
      AND ($6=0 OR id=$6)
    ORDER BY built_at DESC,id DESC LIMIT $7)
SELECT id,built_at,hash,
    CASE WHEN pg_catalog.octet_length(plan::text) <= $5 THEN plan END
    FROM saved ORDER BY built_at DESC,id DESC`

func (out *SavedChecklists) read(ctx context.Context, tx pgx.Tx, id int64) error {
	rows, err := tx.Query(ctx, savedChecklistsSQL, out.Database, out.Current, out.Method, out.Peer,
		maxSavedPlanBytes, id, checklistLimit+1)
	if err != nil {
		return fmt.Errorf("query checklist history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Revisions) == checklistLimit {
			out.More = true
			continue
		}
		var row ChecklistRevision
		var data []byte
		if err := rows.Scan(&row.ID, &row.StoredAt, &row.Hash, &data); err != nil {
			return fmt.Errorf("read checklist revision: %w", err)
		}
		if err := out.add(row, data, id); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("finish checklist history: %w", err)
	}
	if id > 0 && len(out.Revisions) == 0 {
		return ErrMissingChecklist
	}
	return nil
}

func (out *SavedChecklists) add(row ChecklistRevision, data []byte, id int64) error {
	if row.ID <= 0 || row.StoredAt.Unix() <= 0 || row.StoredAt.UTC().Year() > 9999 ||
		len(row.Hash) != 64 || strings.Trim(row.Hash, "0123456789abcdef") != "" ||
		len(data) > maxSavedPlanBytes {
		return ErrInvalidBrief
	}
	var b Brief
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		return fmt.Errorf("%w: unreadable stored checklist", ErrInvalidBrief)
	}
	if b.Database != out.Database || b.Target.Major != out.Current || b.Method != out.Method ||
		b.TargetDatabase != out.Peer || b.Source.Major < 14 || b.Source.Major >= out.Current ||
		b.Hash != row.Hash {
		return ErrInvalidBrief
	}
	row.StoredAt = row.StoredAt.UTC()
	row.Source, row.Target = b.Source.Major, b.Target.Major
	out.Revisions = append(out.Revisions, row)
	if id > 0 {
		if id != row.ID || len(out.Revisions) != 1 || briefHash(b) != row.Hash ||
			!orderedChecklist(b.Checklist) || !b.storedReindexOwner() {
			return ErrInvalidBrief
		}
		out.Checklist = b.Checklist
	}
	return nil
}

func orderedChecklist(steps []ChecklistStep) bool {
	names := [...]string{"resolve_blockers", "extension_path", "reindex_plan", "slot_plan",
		"rehearsal", "cutover", "post_upgrade"}
	if len(steps) != len(names) {
		return false
	}
	for i, s := range steps {
		if s.Order != i+1 || s.Step != names[i] || strings.TrimSpace(s.Title) == "" ||
			strings.TrimSpace(s.Detail) == "" || !checklistOwner(s) {
			return false
		}
	}
	return true
}

// Old plans assigned the third step to pg_sage. A text review on the
// source instead assigns the check before and after cutover to the operator.
func (b Brief) storedReindexOwner() bool {
	step := b.Checklist[2]
	if step.Owner == "pg_sage" {
		return true
	}
	t := Target{Major: b.Target.Major, Method: b.Method}
	re := b.CollationReindex
	return (re.needsOperator() || re.InventoryComplete && t.physicalText19(b.Source.Major)) &&
		step.Title == "Check stored search data and plan index rebuilds" &&
		strings.HasSuffix(b.Checklist[6].Detail,
			"Repeat the text and index checks from step 3 after cutover.")
}

func checklistOwner(s ChecklistStep) bool {
	switch s.Step {
	case "reindex_plan", "post_upgrade":
		// The final checks used to belong to pg_sage. New plans can
		// require maintenance by the operator before those checks.
		return s.Owner == "pg_sage" || s.Owner == "operator"
	default:
		return s.Owner == "operator"
	}
}
