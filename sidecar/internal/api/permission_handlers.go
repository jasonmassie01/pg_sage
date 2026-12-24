package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/permission"
)

const permissionPath = "/api/v1/databases/{db}/permission"

type permissionWrite struct {
	Level           permission.Permission `json:"level"`
	Version         int64                 `json:"version"`
	Confirm         bool                  `json:"confirm"`
	RegistrationKey string                `json:"registration_key"`
}

func decodePermission(w http.ResponseWriter, r *http.Request, p *permissionWrite) bool {
	u := UserFromContext(r.Context())
	if u == nil || u.ID <= 0 || u.Role != "admin" || earned.CheckHumanApprover(cardApprover(r)) != nil {
		denyCode(w, "Sign in as an administrator to change permissions.",
			"human_approval_required", http.StatusForbidden)
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		d.Decode(p) != nil || !errors.Is(d.Decode(new(struct{})), io.EOF) ||
		p.Version < 1 || !p.Level.Valid() {
		denyCode(w, "Choose watch, ask or act and include the current version.",
			"invalid_request", http.StatusBadRequest)
		return false
	}
	if p.Level == permission.ActFor && !p.Confirm {
		denyCode(w, "Confirm automatic work for this database.",
			"confirm_required", http.StatusBadRequest)
		return false
	}
	return true
}

func permissionHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var change permissionWrite
		if r.Method == http.MethodPut && !decodePermission(w, r, &change) {
			return
		}
		if mgr == nil {
			permissionFailure(w, permission.ErrUnavailable)
			return
		}
		inst := mgr.GetInstance(r.PathValue("db"))
		if inst == nil || inst.Name == "all" {
			denyCode(w, "Select one registered database.", "unknown_database", 404)
			return
		}
		if inst.Executor == nil || inst.Executor.PermissionStore() == nil {
			permissionFailure(w, permission.ErrUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		reg := bindCardRegistration(inst)
		var row permission.Record
		var err error
		if r.Method == http.MethodPut {
			actor := "user:" + strconv.FormatInt(int64(UserFromContext(ctx).ID), 10)
			row, err = savePermission(ctx, mgr, reg, change, actor)
		} else {
			row, err = inst.Executor.PermissionStore().Read(ctx)
		}
		if err != nil {
			permissionFailure(w, err)
			return
		}
		if !reg.current(mgr) {
			permissionFailure(w, permission.ErrConflict)
			return
		}
		showPermission(w, row, reg, time.Now())
	}
}

func savePermission(ctx context.Context, mgr *fleet.DatabaseManager, reg cardRegistration,
	p permissionWrite, actor string) (permission.Record, error) {
	if reg.key == "" || p.RegistrationKey != reg.key {
		return permission.Record{}, permission.ErrConflict
	}
	var row permission.Record
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		name := reg.inst.Name
		_, err := op.ValidateReplacement(name, name, reg.inst)
		if err != nil || reg.inst.RegistrationKey() != reg.key {
			return permission.ErrConflict
		}
		row, err = reg.inst.Executor.PermissionStore().Save(ctx, p.Level, p.Version, actor)
		return err
	})
	if err == nil && row.Level != permission.Watch {
		reg.inst.Executor.RequestReview()
	}
	return row, err
}

func permissionFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, permission.ErrFile):
		denyCode(w, "Set in the configuration file.", "set_in_file", 409)
	case errors.Is(err, permission.ErrConflict):
		denyCode(w, "The database or its permission changed. Refresh and review it again.",
			"permission_changed", 409)
	default:
		denyCode(w, "Could not confirm the permission. Refresh before trying again.",
			"not_saved", 503)
	}
}

var kindNames = map[permission.Kind]string{
	permission.Upkeep:         "Clean up tables and refresh their numbers",
	permission.TableSettings:  "Adjust table settings and statistics",
	permission.IndexAdd:       "Build an index when size and safety are known",
	permission.IndexRemove:    "Remove or replace an index",
	permission.ServerSettings: "Change database or server settings",
	permission.Schema:         "Change tables or data",
	permission.Security:       "Change access",
	permission.StuckWork:      "Stop a session",
}

func showPermission(w http.ResponseWriter, row permission.Record, reg cardRegistration, now time.Time) {
	day := row.Day(now)
	kinds := make([]map[string]any, 0, len(kindNames))
	for _, k := range permission.Kinds() {
		example := func(level permission.Permission) permission.Decision {
			return permission.Decide(permission.Input{Kind: k, Permission: level,
				LearningDay: day, Validated: true, Privileged: true, SteppedBack: row.RequiresReview(k)})
		}
		current := example(row.Level)
		kinds = append(kinds, map[string]any{"kind": k, "text": kindNames[k],
			"risk_order": k.Risk(), "reason_code": current.Reason, "fix": current.Fix,
			"watch": example(permission.Watch).Verdict, "ask": example(permission.AskMe).Verdict,
			"act": example(permission.ActFor).Verdict, "now": current.Verdict, "reason": current.Text})
	}
	trust := reg.inst.Executor.TrustCeiling()
	// Never prompt on a file pin, an upgraded default, a copied database,
	// or within 30 days of choosing Ask. This is eligibility only.
	eligible := row.Source == "settings" && row.Notice == "" && reg.inst.Executor.ExecutorEnabled() &&
		permission.ShouldOffer(row.Level, row.LearningStarted, row.UpdatedAt, now)
	jsonResponse(w, struct {
		permission.Record
		Key       string           `json:"registration_key"`
		Kinds     []map[string]any `json:"kinds"`
		AlwaysAsk []string         `json:"always_ask"`
		Learning  map[string]any   `json:"learning"`
		Quiet     string           `json:"quiet_hours"`
		Enabled   bool             `json:"executor_enabled"`
	}{row, reg.key, kinds, []string{"Delete data", "Remove or replace an index",
		"Change server settings", "Block writes", "Change access", "Change the schema",
		"Stop a session", "Take a step without a safe way back"},
		map[string]any{"day": day, "of": permission.LearnDays,
			"review_eligible": eligible, "ends_at": row.LearningStarted.Add(7 * 24 * time.Hour)}, trust.MaintenanceWindow,
		reg.inst.Executor.ExecutorEnabled()})
}
