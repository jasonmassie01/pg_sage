package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/pg-sage/sidecar/internal/drill"
	"github.com/pg-sage/sidecar/internal/fleet"
)

var (
	ErrRestoreCost    = errors.New("this restore may incur a cost")
	ErrRestoreStopped = errors.New("emergency stop is set or could not be checked")
)

type RestoreTest interface {
	Start(context.Context, *fleet.DatabaseInstance, string) (string, error)
	Running(*fleet.DatabaseInstance) bool
}

type restoreRequest struct {
	RegistrationKey string `json:"registration_key"`
	AcceptCost      bool   `json:"accept_cost"`
	Estimate        string `json:"estimate"`
}

func restoreTestHandler(mgr *fleet.DatabaseManager, d drillReads) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !recoveryAdmin(r) {
			denyCode(w, "Sign in as an administrator.", "human_approval_required", 403)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		var req restoreRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
			dec.Decode(&req) != nil || !errors.Is(dec.Decode(new(struct{})), io.EOF) ||
			(!req.AcceptCost && req.Estimate != "") {
			denyCode(w, "Check the restore test request.", "invalid_request", 400)
			return
		}
		if d.start == nil || mgr == nil {
			restoreProblem(w, drill.ErrDisabled, "")
			return
		}
		inst := mgr.GetInstance(r.PathValue("db"))
		if inst == nil || inst.Name == "all" {
			denyCode(w, "Select a registered database.", "unknown_database", 404)
			return
		}
		if req.RegistrationKey == "" || inst.RegistrationKey() != req.RegistrationKey {
			denyCode(w, "Refresh before testing this database.", "database_changed", 409)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), drillReadTimeout)
		defer cancel()
		estimate, err := d.start.Start(ctx, inst, req.Estimate)
		if err != nil {
			restoreProblem(w, err, estimate)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		jsonResponse(w, map[string]any{"database": inst.Name, "running": true})
	}
}

func restoreProblem(w http.ResponseWriter, err error, estimate string) {
	switch {
	case errors.Is(err, drill.ErrDisabled):
		denyCode(w, "Set up a restore command or clone provider and enable restore tests.",
			"not_configured", 409)
	case errors.Is(err, drill.ErrBusy):
		denyCode(w, "Wait for another database to finish its test.", "too_many_running", 409)
	case errors.Is(err, drill.ErrRunning):
		denyCode(w, "This database already has a test in progress.", "already_running", 409)
	case errors.Is(err, ErrRestoreCost):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		jsonResponse(w, map[string]string{"code": "costs_money", "estimate": estimate,
			"error": "Review the cost of a full copy before you start."})
	case errors.Is(err, ErrRestoreStopped):
		denyCode(w, "Confirm the emergency stop is clear.", "emergency_stop", 409)
	default:
		denyCode(w, "Could not confirm a restore test. Check the leader and refresh.",
			"unavailable", 503)
	}
}
