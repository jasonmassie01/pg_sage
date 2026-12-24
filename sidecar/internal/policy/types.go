package policy

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

type Verdict string

const (
	VerdictExecute       Verdict = "execute"
	VerdictQueueApproval Verdict = "queue_approval"
	VerdictPark          Verdict = "park"
	VerdictBlocked       Verdict = "blocked"
	VerdictObserveOnly   Verdict = "observe_only"
)

type RiskTier string

const (
	RiskReadOnly RiskTier = "read_only"
	RiskSafe     RiskTier = "safe"
	RiskModerate RiskTier = "moderate"
	RiskHigh     RiskTier = "high"
)

type Guardrail string

const GuardrailApprovalRequired Guardrail = "approval_required"

type Reason string

const (
	ReasonAuthorized       Reason = "authorized"
	ReasonExecutorDisabled Reason = "executor_disabled"
	ReasonEmergencyStop    Reason = "emergency_stop"
	// ReasonStopUnknown: the emergency-stop switch could not be read.
	ReasonStopUnknown              Reason = "stop_unknown"
	ReasonReplicaMutation          Reason = "replica_mutation"
	ReasonNoTypedContract          Reason = "no_typed_contract"
	ReasonObserveOnly              Reason = "observe_only"
	ReasonPolicyUnavailable        Reason = "policy_unavailable"
	ReasonApprovalRequired         Reason = "approval_required"
	ReasonUnknownGuardrail         Reason = "unknown_guardrail"
	ReasonNoSpace                  Reason = "not_enough_space"
	ReasonBudgetExceeded           Reason = "budget_exceeded"
	ReasonBlastRadiusExceeded      Reason = "blast_radius_exceeded"
	ReasonRateLimitExceeded        Reason = "rate_limit_exceeded"
	ReasonOutsideMaintenanceWindow Reason = "outside_maintenance_window"
	// ReasonWindowClosing withholds a moderate or high action inside its
	// window when the window closes before window_start_margin_minutes.
	ReasonWindowClosing         Reason = "window_closing"
	ReasonDeadlineOverride      Reason = "deadline_override"
	ReasonUnknownRiskTier       Reason = "unknown_risk_tier"
	ReasonChangeClassNotAllowed Reason = "change_class_not_allowed"
	ReasonTrustRampNotSatisfied Reason = "trust_ramp_not_satisfied"
	ReasonProviderUnsupported   Reason = "provider_unsupported"
	ReasonOperatorApproved      Reason = "operator_approved"
	ReasonUnknownTrustLevel     Reason = "unknown_trust_level"
	ReasonSQLValidationDegraded Reason = "sql_validation_degraded"
	// ReasonRefusedByPolicy sends a self-initiated action that matches a
	// refusal_set token to a human; Decision.Detail names the token.
	ReasonRefusedByPolicy Reason = "refused_by_policy"
	// ReasonDDLConflict parks an action whose DDL lease overlaps another
	// writer; it is retried next cycle and is not a failure.
	ReasonDDLConflict Reason = "ddl_conflict"
	// ReasonNarrowing executes a narrowing contract (§6.2.4).
	ReasonNarrowing Reason = "narrowing"
	// ReasonNarrowingDuringStop executes a narrowing contract while a hard
	// stop (emergency stop, disabled executor, replica) blocks the rest.
	ReasonNarrowingDuringStop Reason = "narrowing_during_stop"
	// ReasonTargetMismatch blocks a self-initiated statement that changes
	// another relation than the one its finding or proposal names
	// (executor-08); Decision.Detail names both. No approval lifts it.
	ReasonTargetMismatch Reason = "target_mismatch"
	// ReasonDropRestore executes the soft-drop restore of an index pg_sage
	// dropped itself, past a trust downgrade (executor-01).
	ReasonDropRestore Reason = "drop_restore_bypass"
)

// RollbackClass states how an action is undone. It mirrors the executor
// contract's rollback class.
type RollbackClass string

const (
	RollbackReversible       RollbackClass = "reversible"
	RollbackNoRollbackNeeded RollbackClass = "no_rollback_needed"
	RollbackNotApplicable    RollbackClass = "not_applicable"
	RollbackApplication      RollbackClass = "application_rollback"
	RollbackForwardFixOnly   RollbackClass = "forward_fix_only"
	RollbackNotReversible    RollbackClass = "not_reversible"
	// RollbackMitigationOnly: the action mitigates an incident and cannot be
	// undone, but it changes no data or schema (a backend cancel).
	RollbackMitigationOnly RollbackClass = "mitigation_only"
)

// DropKind classifies the object an action drops. Derivable objects
// (indexes) can be rebuilt from a recorded definition; non-derivable ones
// (tables, columns, constraints, sequences, schemas, replication slots)
// carry data or state that a definition cannot restore.
type DropKind string

const (
	DropDerivable    DropKind = "derivable"
	DropNonDerivable DropKind = "non_derivable"
)

type DeadlineKind string

const (
	DeadlineXID  DeadlineKind = "xid"
	DeadlineDisk DeadlineKind = "disk"
)

type Urgency string

const UrgencyCritical Urgency = "critical"

type DeadlineContext struct {
	Kind    DeadlineKind
	Urgency Urgency
	HardAt  time.Time
}

type ActionContract struct {
	ActionType string
	RiskTier   RiskTier
	Guardrails []Guardrail
	// ProviderSupport lists the providers that can run the action; empty
	// means every provider.
	ProviderSupport []string
	// RollbackClass is how the action is undone; empty declares nothing.
	RollbackClass RollbackClass
	// DropKind classifies a dropped object. Empty means the gate derives
	// it from the request SQL.
	DropKind DropKind
	// Narrowing marks a contract that only takes access away (spec
	// §6.2.4: guard_revoke, guard_freeze, the kill steps,
	// guard_watchdog_cancel, estate_quarantine). It passes the hard stops,
	// trust level, standing document, budgets and windows; it is still
	// validated, provider- and fact-checked and recorded.
	Narrowing bool
}

type ActionRequest struct {
	DatabaseID      *int64
	Contract        *ActionContract
	Arguments       json.RawMessage
	InternalControl bool
	SQL             string
	TargetObjs      []string
	Feature         string
	Deadline        *DeadlineContext
	Evidence        map[string]any
	IsReplica       bool
	// TargetsNameNoRelation marks targets that name a setting, the
	// instance, a database or a query, not a relation: the facts binder
	// matches only their slot targets ("slot:<name>"). Every other check
	// (leases, budgets, the one-object L3 rule) still sees TargetObjs.
	TargetsNameNoRelation bool
	// TargetMismatch, when set, says the statement changes another
	// relation than the request names: the gate blocks it as
	// target_mismatch with this detail.
	TargetMismatch string
	// ExplainFamily asks Explain for an action family's readiness, where no
	// concrete SQL exists. Authorize ignores it and always validates SQL.
	ExplainFamily bool
	// OperatorApproved marks a request a human approved: tier, ramp,
	// execution mode and self-initiated usage limits no longer apply.
	OperatorApproved bool
	// OwnerDeclared marks a request that runs under an owner's explicit
	// declaration (a retention contract), which is its authority.
	OwnerDeclared bool
	// IncidentFamily names the Sage SRE incident family this action
	// remediates; the earned-autonomy ledger governs self-initiated
	// requests that carry one (M7).
	IncidentFamily string
	// EvidenceObservedAt is when the evidence behind the action was
	// observed; stale evidence downgrades earned autonomy.
	EvidenceObservedAt time.Time
	// LeaseHeld marks the re-authorization that follows this action's own
	// change lease, which is therefore not a concurrent writer.
	LeaseHeld bool
	// Rollback marks a request that undoes a change pg_sage made. Only the
	// executor's rollback paths set it. The trust ledger never withholds it
	// and the kind budgets do not park it (BudgetBypassFor); the rest of the
	// gate still binds.
	Rollback bool
	// Principal is the agent a request comes from (spec §6.2); nil
	// for pg_sage's own actions and people's. Authorize and Explain fill it
	// from the context (WithPrincipalRef) when the caller left it nil.
	Principal *PrincipalRef
	// CapabilityClass is the agent capability class (§5.2) of an
	// agent-originated request; "" derives it from the MCP tool.
	CapabilityClass string
	// ArtifactHash is the request-envelope hash (§6.9, §6.13), or "".
	ArtifactHash string
	// assumeWindowOpen evaluates the operator path as if the maintenance
	// windows were open: only Explain sets it, to compute WindowOnly.
	assumeWindowOpen bool
}

type Decision struct {
	IndexSpace  *IndexSpace
	Verdict     Verdict
	RiskTier    RiskTier
	Reason      Reason
	Detail      string
	Guardrails  []Guardrail
	OffWindowOK bool
	EvidenceID  string
	DecisionID  int64
	// LockCeilingMS is the policy's lock_duration_ceiling_ms on an execute
	// verdict (0 = no ceiling). In-transaction DDL caps lock_timeout by it.
	LockCeilingMS int64
	// SerializeMode is the policy's serialize_mode on an execute verdict:
	// what a change lease conflict does (park, or wait in the lease queue).
	SerializeMode string
	// BudgetKind is the budget the request was charged to, and
	// RowsRewritten its own estimate of rows rewritten, when the gate
	// read usage (self-initiated, non-read-only requests).
	BudgetKind    BudgetKind
	RowsRewritten int64
	// Trusted is what the gate would have decided had the request's ledger
	// pair been trusted at L3; set only when the ledger withheld it
	// (roadmap 1.4, shadow mode).
	Trusted *TrustedVerdict
	// VerificationWait is the in-flight verification on the request's
	// object that parked it, that an operator approval overrode, or that
	// was released at its hard deadline (one change per object).
	VerificationWait *VerificationWait
	// PolicyReadError is why the standing policy could not be read when a
	// revert ran anyway (policy-05): it ran under safety.lock_timeout_ms.
	PolicyReadError string
	// PolicyVersion and PolicySHA256 name the standing-policy document the
	// gate evaluated (policy-03). A decision made before the gate read one
	// (a hard stop, a failed read) carries 0 and "".
	PolicyVersion int64
	PolicySHA256  string
	// WindowOnly marks an Explain of an operator approval whose only
	// refusal is the maintenance window (outside it, or closing): with the
	// window open it would execute, so the approval can be scheduled for
	// the next opening (policy-04). Authorize never sets it.
	WindowOnly bool
}

// RuntimeState is the live authority snapshot for one authorization.
// Tier3Safe, Tier3Moderate, RampStart and InConfiguredWindow carry the
// sidecar config ceilings (trust.tier3_*, the trust ramp and
// trust.maintenance_window). Their zero values fail closed: a caller that
// does not supply them never gets autonomous safe/moderate execution.
type RuntimeState struct {
	IndexSpace *IndexSpace
	// Nil belongs to legacy embedders. A failed production read yields an empty
	// record, distinct from no store, and withholds all mutations.
	Permission      *permission.Record
	ExecutorEnabled bool
	EmergencyStop   bool
	// StopUnknown: the switch could not be read. Nothing new starts, and
	// the decision does not claim that somebody pressed stop.
	StopUnknown   bool
	IsReplica     bool
	TrustLevel    string
	ExecutionMode string
	Tier3Safe     bool
	Tier3Moderate bool
	RampStart     time.Time
	// SafeRampAge and ModerateRampAge are trust.ramp_safe_hours and
	// trust.ramp_moderate_hours. Zero takes the spec ramp (8 / 31 days);
	// see rampAge for the floors.
	SafeRampAge        time.Duration
	ModerateRampAge    time.Duration
	InConfiguredWindow bool
	// Provider is the target's platform (cloud-sql, rds, ...); empty or
	// "self-managed" means plain postgres.
	Provider string
	// WindowConfigured reports whether trust.maintenance_window is set. An
	// unset window restricts autonomous moderate actions but not operator
	// approvals.
	WindowConfigured bool
	// TrustWindow is the trust.maintenance_window expression ("" when it
	// is unset or disabled). The start margin and the next-window planner
	// read when it closes and opens; "" with WindowConfigured never opens.
	TrustWindow string
	// SQLValidationDegraded reports a build without the parse-tree SQL
	// layer (no cgo). Mutations it would run unattended go to approval.
	SQLValidationDegraded bool
}

const (
	TrustObservation  = "observation"
	TrustAdvisory     = "advisory"
	TrustAutonomous   = "autonomous"
	ExecutionAuto     = "auto"
	ExecutionApproval = "approval"
	ExecutionManual   = "manual"
)

// LimitUsage is the rolling window of the request's budget kind if the
// request runs. Rows rewritten are one budget shared by every kind.
type LimitUsage struct {
	StorageBytes int64
	// RowsRewritten is the window's recorded rewrites plus the request's
	// own estimate, RequestRowsRewritten.
	RowsRewritten        int64
	RequestRowsRewritten int64
	// TablesInWindow is the distinct tables the window holds if the
	// request runs (the ones already touched plus the request's own).
	TablesInWindow               int64
	SelfInitiatedChangesInWindow int64
	// TablesFreeAt, ChangesFreeAt and RowsFreeAt are when the window next
	// frees a table, a change or rewritten rows (zero: nothing to free).
	TablesFreeAt  time.Time
	ChangesFreeAt time.Time
	RowsFreeAt    time.Time
}

type Gate interface {
	Authorize(context.Context, ActionRequest) Decision
}

// Explainer evaluates a request exactly as Authorize would without
// recording a decision, for operator-facing readiness and previews.
type Explainer interface {
	Explain(context.Context, ActionRequest) Decision
}

type GateConfig struct {
	Runtime                func(context.Context, ActionRequest) (RuntimeState, error)
	ValidateSQL            func(string) error
	Policy                 func(context.Context, ActionRequest) (Document, error)
	Usage                  func(context.Context, ActionRequest) (LimitUsage, error)
	WindowObserved         func()
	RecordDecision         func(context.Context, ActionRequest, Decision) (string, error)
	RecordDecisionDetailed func(context.Context, ActionRequest, Decision) (string, int64, error)
	Now                    func() time.Time
	// Autonomy is the earned-autonomy ledger (M7); nil leaves verdicts as
	// trust, mode, tiers, the ramp and windows decide them. A limiter that
	// implements AutonomyScope governs every request it names (roadmap
	// 1.2); otherwise only incident-family requests.
	Autonomy AutonomyLimiter
	// Serialize, when set, runs the usage read and the decision record of
	// a budget-spending request in one transaction holding a lock shared
	// by every sidecar on the database. It returns the context Usage and
	// the recorder run under and done(commit), which ends the transaction.
	Serialize func(context.Context, ActionRequest) (context.Context, func(commit bool) error,
		error)
	// Facts answers which confirmed facts bind a request (roadmap 2.3); nil
	// consults none. A binding blocks the request: facts only narrow.
	Facts FactBinder // Verification lists the changes still being verified on a request's
	// objects (one change per object); nil consults none.
	Verification VerificationTracker
	// Agents decides agent-originated requests (Principal != nil, §6.2.2
	// A4); nil means agent governance is off and such requests are capped
	// at L2 (approval).
	Agents AgentDecider
	// RecordFailed, when set, hears every decision the gate could not
	// record, with the error; the gate then answers blocked
	// policy_unavailable (fail closed). The executor counts and logs it.
	RecordFailed func(context.Context, ActionRequest, Decision, error)
}

var (
	ErrPolicyNotFound = errors.New("policy not found")
	ErrPolicyInvalid  = errors.New("policy invalid")
)
