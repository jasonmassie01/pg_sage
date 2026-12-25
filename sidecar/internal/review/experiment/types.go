// Package experiment measures a proposed statistics change on one disposable
// clone. Results are advisory and never authorize either production operation.
package experiment

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/clone"
)

// Runner is configured once per database. Approval permits the two fixed
// clone-only aggregate probes below, not arbitrary statements or values.
type Runner struct {
	Database   string
	Production *pgxpool.Pool
	Provider   clone.Provider
	Approved   bool
	MaxAge     time.Duration
	Timeout    time.Duration
}

type Probe string

const (
	IntegerZero Probe = "integer_equals_zero"
	NotNull     Probe = "is_not_null"
)

type Request struct {
	Database   string `json:"database"`
	Schema     string `json:"schema"`
	Table      string `json:"table"`
	Column     string `json:"column"`
	Target     int    `json:"target"`
	Probe      Probe  `json:"probe"`
	EvidenceID string `json:"evidence_id"`
}

// Target is -1 for inheritance, even on servers representing it as NULL.
// Default is the session setting observed at the time of the experiment.
type State struct {
	DatabaseOID   uint32  `json:"database_oid"`
	RelationOID   uint32  `json:"relation_oid"`
	FileNode      uint32  `json:"file_node"`
	Attribute     int     `json:"attribute"`
	TypeOID       uint32  `json:"type_oid"`
	Target        int     `json:"target"`
	Inherited     bool    `json:"inherited"`
	Default       int     `json:"default_statistics_target"`
	DefaultSource string  `json:"default_source"`
	Major         int     `json:"major"`
	Rows          float64 `json:"estimated_rows"`
	Bytes         int64   `json:"heap_bytes"`
}

type Fidelity struct {
	Source   *State    `json:"source,omitempty"`
	Clone    *State    `json:"clone,omitempty"`
	Matched  bool      `json:"matched"`
	Snapshot time.Time `json:"snapshot"`
	Limits   string    `json:"limits"`
}

type Budget struct {
	TotalMS      int64 `json:"total_ms"`
	MaxAgeMS     int64 `json:"max_snapshot_age_ms"`
	MaxHeapBytes int64 `json:"max_heap_bytes"`
	StatementMS  int   `json:"statement_ms"`
	LockMS       int   `json:"lock_ms"`
}

type Measurement struct {
	Target    int   `json:"target"`
	Estimate  int64 `json:"estimated_rows"`
	Actual    int64 `json:"actual_rows"`
	ErrorRows int64 `json:"absolute_error_rows"`
	RefreshMS int64 `json:"refresh_ms"`
}

type Operation struct {
	ActionType       string `json:"action_type"`
	SQL              string `json:"sql"`
	RequiresApproval bool   `json:"requires_approval"`
	StatementMS      int    `json:"statement_timeout_ms"`
	LockMS           int    `json:"lock_timeout_ms"`
}

type Proposal struct {
	Prior         State     `json:"prior"`
	Set           Operation `json:"set"`
	Refresh       Operation `json:"refresh"`
	Restore       string    `json:"restore_setting"`
	Alternative   string    `json:"alternative"`
	Prerequisites string    `json:"prerequisites"`
	Verification  string    `json:"verification"`
	RecoveryLimit string    `json:"recovery_limit"`
}

// Digest binds the request, measured values and cleanup to the same receipt.
// It is a content identifier, never a grant.
type Result struct {
	Budget      Budget       `json:"budget"`
	Status      string       `json:"status"`
	Reason      string       `json:"reason"`
	Request     Request      `json:"request"`
	Profile     string       `json:"profile"`
	StartedAt   time.Time    `json:"started_at"`
	CompletedAt time.Time    `json:"completed_at"`
	ReceiptID   int64        `json:"receipt_id,omitempty"`
	ReceiptText string       `json:"receipt_id_text,omitempty"`
	CloneState  string       `json:"clone_state,omitempty"`
	Cost        clone.Cost   `json:"cost"`
	Cleaned     bool         `json:"cleaned"`
	Fidelity    Fidelity     `json:"fidelity"`
	Before      *Measurement `json:"before,omitempty"`
	Control     *Measurement `json:"control,omitempty"`
	After       *Measurement `json:"after,omitempty"`
	Proposal    *Proposal    `json:"proposal,omitempty"`
	Digest      string       `json:"digest"`
}

func (r Result) digest() string {
	r.Digest = ""
	raw, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
