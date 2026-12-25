package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/outcomes"
)

func parseActivity(r *http.Request) (outcomes.ActivityQuery, error) {
	q := outcomes.ActivityQuery{Now: time.Now().UTC()}
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || v.Get("view") != "activity" || (v.Has("since") && v.Has("after")) {
		return q, errors.New("use view=activity with either since or after")
	}
	for key, values := range v {
		switch key {
		case "view", "since", "after", "database", "limit":
		default:
			return q, errors.New("activity supports only database, since, after and limit")
		}
		if len(values) != 1 {
			return q, errors.New("use each activity parameter once")
		}
	}
	if v.Has("after") {
		q.After, err = time.Parse(time.RFC3339Nano, v.Get("after"))
		if err != nil || q.After.IsZero() {
			return q, errors.New("after must be an RFC 3339 timestamp")
		}
	}
	if q.Since, err = outcomes.ParseSince(v.Get("since")); err != nil {
		return q, err
	}
	q.Limit, err = outcomes.ParseLimit(v.Get("limit"))
	return q, err
}

func serveActivity(w http.ResponseWriter, req *http.Request,
	visible, targets *fleet.DatabaseManager) {
	w.Header().Set("Cache-Control", "private, no-store")
	q, err := parseActivity(req)
	if err != nil {
		deny(w, err.Error(), http.StatusBadRequest)
		return
	}
	db, ok := readDatabaseParam(w, req)
	if !ok || rejectUnknownDatabase(w, visible, db) {
		return
	}
	names := inboxDatabases(visible, nil)
	if oneDatabase(db) != "" {
		names = []string{db}
	}
	ctx := req.Context()
	mayOffer, err := activityAccess(ctx, targets)
	if err != nil {
		slog.Error("activity access check failed", "error", err)
		writeGrantStoreUnavailable(w)
		return
	}
	res := outcomes.NewActivity(q)
	for _, name := range names {
		var inst *fleet.DatabaseInstance
		if visible != nil {
			inst = visible.GetInstance(name)
		}
		if inst == nil || inst.Pool == nil {
			res.Unread(name, "not connected")
			continue
		}
		part, err := outcomes.ReadActivity(ctx, inst.Pool, name, q)
		if err != nil {
			slog.Error("activity read failed", "database", name, "error", err)
			res.Unread(name, "the ledger could not be read")
			continue
		}
		if !part.Coverage.Missed && mayOffer(inst) {
			setRollbackCandidates(part.Rows)
			setRollbackCandidates(part.Outstanding)
		}
		res.Add(part)
	}
	jsonResponse(w, res)
}

// The authorized read view selects every row. Only use the live manager
// to veto a candidate (e.g. a draining member moved to observe-only).
// A candidate is an invitation to review. The normal POST rechecks policy.
func activityAccess(ctx context.Context, targets *fleet.DatabaseManager) (
	func(*fleet.DatabaseInstance) bool, error) {
	user := UserFromContext(ctx)
	var grants map[string]string
	if a := databaseAuthzFrom(ctx); a != nil && user != nil && user.Role == auth.RoleOperator {
		var err error
		grants, err = a.grants.UserDatabaseGrants(ctx, user.ID)
		if err != nil {
			return nil, err
		}
	}
	return func(inst *fleet.DatabaseInstance) bool {
		if user == nil || targets == nil || inst.Executor == nil || oneDatabase(inst.Name) == "" ||
			validateDatabaseParam(inst.Name) != nil {
			return false
		}
		role := auth.EffectiveDatabaseRole(user.Role, grants, inst.Name)
		if !auth.RoleAtLeast(role, auth.RoleOperator) {
			return false
		}
		target, err := targets.ActionTarget(inst.Name)
		if err != nil || target != inst || targets.InstanceStopped(inst) ||
			!inst.ConfigSnapshot().IsExecutorEnabled() ||
			!inst.Executor.ExecutorEnabled() || inst.Executor.StandingPolicyGate() == nil {
			return false
		}
		return config.TrustRank(inst.Executor.TrustLevel()) >= config.TrustRank("advisory")
	}, nil
}

func setRollbackCandidates(rows []outcomes.ActivityRow) {
	for i, a := range rows {
		rows[i].RollbackCandidate = a.ActionID > 0 && a.RollbackState == outcomes.RollbackAvailable
	}
}
