package upgradecheck

import (
	"time"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// The upgrade brief (drill-02a) turns one readiness run into a dated plan
// per database: what blocks the upgrade, each extension's path, each
// logical slot's plan, the indexes to reindex, what waiting costs at the
// operator's rates, and an ordered checklist. It is read-only like the
// checks. Only confirmed collation drift can produce a rebuild proposal.
// The operator verifies text changes and runs the upgrade.

// Support states of a major on its provider.
const (
	SupportSupported = "supported"
	SupportEnded     = "ended"
	SupportUnknown   = "unknown"
)

// Section states: known, or unknown with the reason (and SQLSTATE).
const (
	SectionKnown   = "known"
	SectionUnknown = "unknown"
)

// NoBlockersFound is the blocker summary of a brief with none.
const NoBlockersFound = "no blockers found"

// Cost-of-waiting states.
const (
	CostPriced        = "priced"
	CostUnpriced      = "unpriced"
	CostNotApplicable = "not_applicable"
)

// ReindexAction is the executor action a reindex step becomes
// (internal/executor/contract_maintenance.go).
const ReindexAction = "reindex_concurrently"

// SupportState is one major's support on its provider at the build time.
type SupportState struct {
	Provider string `json:"provider"`
	Major    int    `json:"major"`
	Ends     string `json:"ends,omitempty"`
	Status   string `json:"status"`
	Source   string `json:"source,omitempty"`
}

// BriefVersion is the source or target side of the upgrade.
type BriefVersion struct {
	Major      int          `json:"major"`
	VersionNum int          `json:"version_num,omitempty"`
	Support    SupportState `json:"support"`
}

// AtTargetError preserves ErrInvalidTarget and carries the observed version
// for callers showing why there is no new major to plan for. No checks ran.
type AtTargetError struct {
	error
	Database string
	Version  BriefVersion
}

func (e *AtTargetError) Unwrap() error { return e.error }

// Section is a brief section's state.
type Section struct {
	State    string `json:"state"`
	Reason   string `json:"reason"`
	SQLState string `json:"sqlstate,omitempty"`
}

// Blocker is one thing that stops the upgrade.
type Blocker struct {
	Check  string `json:"check"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
	Total  int    `json:"total"`
}

// BlockerSection lists the blockers; Unknown names checks that could not
// tell, so "no blockers found" never hides them.
type BlockerSection struct {
	Section
	Summary string    `json:"summary"`
	Items   []Blocker `json:"items"`
	Unknown []string  `json:"unknown_checks,omitempty"`
}

// ExtensionStep is one installed extension's path to the target.
type ExtensionStep struct {
	Extension        string   `json:"extension"`
	InstalledVersion string   `json:"installed_version"`
	ActiveVersion    string   `json:"active_version,omitempty"`
	TargetVersions   []string `json:"target_versions"`
	Path             string   `json:"path"`
	Blocker          bool     `json:"blocker"`
}

// ExtensionSection is every installed extension's path.
type ExtensionSection struct {
	Section
	Items []ExtensionStep `json:"items"`
	Total int             `json:"total"`
}

// SlotStep is one logical slot's or subscription's plan.
type SlotStep struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Plugin   string `json:"plugin,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
	Consumer string `json:"consumer"`
	Step     string `json:"step"`
}

// SlotSection is the slot and CDC plan.
type SlotSection struct {
	Section
	Items []SlotStep `json:"items"`
	Total int        `json:"total"`
}

// verifyTextIndex is a comparison on an upgraded copy, never an executor action.
const verifyTextIndex = "verify_text_index"

// ReindexStep distinguishes a proposed rebuild from an operator comparison.
type ReindexStep struct {
	Action       string   `json:"action"`
	Index        string   `json:"index"`
	Table        string   `json:"table,omitempty"`
	Collations   []string `json:"collations,omitempty"`
	PlainTextKey string   `json:"plain_text_key,omitempty"`
	Reason       string   `json:"reason"`
}

// StoredTextStep is a data validation task, separate from index maintenance.
type StoredTextStep struct {
	Column  string `json:"column"`
	Storage string `json:"storage"`
	Reason  string `json:"reason"`
}

// TextReview records a dependency whose semantics cannot be proven from catalogs.
type TextReview struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// CollationDrift preserves version evidence even without an associated index.
type CollationDrift struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Recorded string `json:"recorded"`
	Actual   string `json:"actual"`
}

// ReindexSection separates rebuilding keys from validating stored search data.
// AtLeast marks a lower bound when two capped index inventories may overlap.
type ReindexSection struct {
	Section
	Items             []ReindexStep    `json:"items"`
	Total             int              `json:"total"`
	AtLeast           bool             `json:"at_least,omitempty"`
	InventoryComplete bool             `json:"inventory_complete,omitempty"`
	Drift             []CollationDrift `json:"drift,omitempty"`
	DriftTotal        int              `json:"drift_total,omitempty"`
	Stored            []StoredTextStep `json:"stored,omitempty"`
	StoredTotal       int              `json:"stored_total,omitempty"`
	Review            []TextReview     `json:"review,omitempty"`
	ReviewTotal       int              `json:"review_total,omitempty"`
	Skipped           []string         `json:"skipped,omitempty"`
}

// HoursEstimate is the DBA work the plan needs, an estimate with its
// formula (decision D4: hours lead, dollars where rates exist).
type HoursEstimate struct {
	Low     float64 `json:"low"`
	High    float64 `json:"high"`
	Formula string  `json:"formula"`
}

// CostOfWaiting is what staying on the source major costs: extended
// support months at the operator's rate, never a shipped price.
type CostOfWaiting struct {
	Status              string        `json:"status"`
	Reason              string        `json:"reason"`
	ExtendedSupportFrom string        `json:"extended_support_from,omitempty"`
	Months              int           `json:"months"`
	PerMonth            float64       `json:"per_month"`
	Accrued             float64       `json:"accrued"`
	Currency            string        `json:"currency,omitempty"`
	RateAsOf            string        `json:"rate_as_of,omitempty"`
	Formula             string        `json:"formula,omitempty"`
	DBAHours            HoursEstimate `json:"dba_hours"`
}

// ChecklistStep is one ordered step; Owner is "operator" or "pg_sage".
type ChecklistStep struct {
	Order  int    `json:"order"`
	Step   string `json:"step"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Owner  string `json:"owner"`
}

// Brief is one database's dated upgrade plan.
type Brief struct {
	Database         string           `json:"database"`
	Source           BriefVersion     `json:"source"`
	Target           BriefVersion     `json:"target"`
	Method           string           `json:"method"`
	Provider         string           `json:"provider"`
	TargetDatabase   string           `json:"target_database,omitempty"`
	BuiltAt          time.Time        `json:"built_at"`
	Blockers         BlockerSection   `json:"blockers"`
	ExtensionPath    ExtensionSection `json:"extension_path"`
	SlotPlan         SlotSection      `json:"slot_plan"`
	CollationReindex ReindexSection   `json:"collation_reindex"`
	// ReplicaIdentity preserves named publisher risks, including warnings.
	ReplicaIdentity *Check `json:"replica_identity,omitempty"`
	// Settings retains U6 evidence, including warnings on earlier targets.
	Settings *Check `json:"settings,omitempty"`
	// Preserve the object sample and read gaps across brief history.
	PG19Objects *Check `json:"pg19_objects,omitempty"`
	// ClusterSettings records sibling defaults and missing routine checks.
	ClusterSettings *ClusterSettings `json:"cluster_settings,omitempty"`
	// TargetAvailability flags exploratory choices with no reported provider limit.
	TargetAvailability string `json:"target_availability,omitempty"`
	// QueryTime orders the post-upgrade ANALYZE (drill-02c).
	QueryTime     QueryTimeSection `json:"query_time_share"`
	CostOfWaiting CostOfWaiting    `json:"cost_of_waiting"`
	Checklist     []ChecklistStep  `json:"checklist"`
	// Rehearsal is the latest upgrade rehearsal to this target (drill-02b),
	// carried from brief to brief; it is not part of the content hash.
	Rehearsal *RehearsalReport `json:"rehearsal,omitempty"`
	// Hash identifies the content (BuiltAt excluded); the store keeps a
	// brief only when it differs from the latest.
	Hash string `json:"hash"`
}

// ExtendedSupportRate is the operator's extended-support price
// (cost.rates[].extended_support_per_vcpu_hour) and the instance's vCPUs.
type ExtendedSupportRate struct {
	PerVCPUHour float64
	VCPUs       int
	Currency    string
	AsOf        string
}

// BriefOptions tune one brief.
type BriefOptions struct {
	Options
	// NewestOfferedMajor is the newest major the provider offers, when a
	// cloud adapter reports it; 0 is the newest community major.
	NewestOfferedMajor int
	// SlotConsumers are the confirmed slot_consumer facts, slot subject
	// ('*' matches any characters) to consumer.
	SlotConsumers map[string]string
	// SlotConsumersErr is why the facts could not be read; the consumers
	// are then unknown.
	SlotConsumersErr error
	// Rate prices the cost of waiting; nil leaves it unpriced.
	Rate *ExtendedSupportRate
}

// DefaultTargetMajor is the brief's target when none is asked for: the
// newest major the provider offers, else the newest community major
// (never a major pg_sage has no dated facts for).
func DefaultTargetMajor(offered int) int {
	newest := pgversion.NewestKnownMajor()
	if offered > 0 && offered <= newest {
		return offered
	}
	return newest
}

// supportState is provider's support of major on now's date: the end
// date is the last supported day.
func supportState(provider string, major int, now time.Time) SupportState {
	out := SupportState{Provider: provider, Major: major, Status: SupportUnknown}
	w, ok := pgversion.Support(provider, major)
	if !ok {
		return out
	}
	out.Ends, out.Source = w.End, w.Source
	end := w.EndTime()
	switch {
	case end.IsZero():
	case now.Before(end.Add(24 * time.Hour)):
		out.Status = SupportSupported
	default:
		out.Status = SupportEnded
	}
	return out
}
