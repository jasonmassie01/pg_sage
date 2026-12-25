package executor

import (
	"errors"
	"net/http"
	"strconv"
)

// operatorLease is the typed-target lease an operator action takes on the
// objects its SQL changes; nil when it names none (settings, signals).
// The holder is named after the approving user.
func operatorLease(sql string, approvedBy *int) *TargetLease {
	targets := operatorLeaseTargets(sql)
	if len(targets) == 0 {
		return nil
	}
	actor := "operator"
	if approvedBy != nil {
		actor = "operator:user:" + strconv.Itoa(*approvedBy)
	}
	return &TargetLease{Kind: "operator", Actor: actor, Targets: targets, Intent: sql,
		Operator: true}
}

// ManualExecuteStatus is the HTTP status for an operator action's error:
// 409 while another action holds its object, when an unused-index drop's
// evidence no longer holds, or when the connected role lacks the
// maintenance privilege (vacuum-06: a grant fixes it); 404 for a finding
// that is not actionable, 400 for SQL that does not match it, 503 when the
// change is only held back for now (StartHoldCode), 500 otherwise.
func ManualExecuteStatus(err error) int {
	switch {
	case errors.Is(err, ErrFindingUndo), needsReconciliation(err), errors.Is(err, errTargetChanged),
		errors.Is(err, ErrBackendEvidenceStale),
		errors.Is(err, ErrTargetLeased), errors.Is(err, ErrUnusedEvidenceBroken),
		errors.Is(err, ErrIndexDropRefused), errors.Is(err, ErrDropUndone),
		errors.Is(err, ErrMaintenancePrivilegeMissing), errors.Is(err, errAnalyzeGuard):
		return http.StatusConflict
	case errors.Is(err, ErrFindingNotActionable):
		return http.StatusNotFound
	case errors.Is(err, ErrDisallowedSQL), errors.Is(err, ErrFindingSQLMismatch):
		return http.StatusBadRequest
	case StartHoldCode(err) != "":
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}
