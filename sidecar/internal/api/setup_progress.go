package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/permission"
)

type progressStep struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
}
type openStep struct {
	Step  int    `json:"step"`
	Title string `json:"title"`
}
type setupView struct {
	Database *string        `json:"database"`
	Key      string         `json:"registration_key,omitempty"`
	Done     int            `json:"done"`
	Of       int            `json:"of"`
	Steps    []progressStep `json:"steps"`
	Next     *openStep      `json:"next"`
	Cards    []string       `json:"cards"`
}

var setupList = []progressStep{
	{"connect", "Connect", "todo"}, {"access", "Give access", "todo"},
	{"backup", "Who backs this up?", "todo"}, {"permission", "What may pg_sage do?", "todo"},
	{"reach", "Where to reach you", "todo"},
}

func setupProgress(db string, done map[string]bool, skipped []string) setupView {
	out := setupView{Of: len(setupList), Steps: slices.Clone(setupList), Cards: []string{}}
	if db != "" {
		out.Database = &db
	}
	for i, row := range out.Steps {
		switch {
		case done[row.ID]:
			out.Done++
			out.Steps[i].State = "done"
		case row.ID != "connect" && slices.Contains(skipped, row.ID):
			out.Steps[i].State = "skipped"
		case out.Next == nil:
			out.Next = &openStep{Step: i + 1, Title: row.Title}
		}
	}
	return out
}

type skipSetup struct {
	Database string `json:"database"`
	Step     string `json:"step"`
	Key      string `json:"registration_key"`
}

func readSkip(raw []byte) (skipSetup, error) {
	var p skipSetup
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) && decoder.Decode(&p) == nil &&
		errors.Is(decoder.Decode(new(struct{})), io.EOF) && p.Database != "" && p.Database != "all" &&
		validateDatabaseParam(p.Database) == nil && p.Key != "" {
		switch p.Step {
		case "access", "backup", "permission", "reach":
			return p, nil
		}
	}
	return p, errors.New("choose the current database and a step after Connect")
}

func skipRequest(w http.ResponseWriter, r *http.Request) (skipSetup, bool) {
	var p skipSetup
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		names := r.URL.Query()["database"]
		name, ok := readDatabaseParam(w, r)
		if !ok {
			return p, false
		}
		if len(names) > 1 {
			deny(w, "Choose one database.", 400)
			return p, false
		}
		p.Database = name
		return p, true
	}
	if !recoveryAdmin(r) {
		deny(w, "Sign in as an administrator.", 403)
		return p, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSetupBody))
	if err == nil {
		p, err = readSkip(raw)
	}
	if err != nil {
		denyCode(w, "Select a database and a step after Connect.", "invalid_request", 400)
		return p, false
	}
	return p, true
}

func setupHandler(mgr *fleet.DatabaseManager, control *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if mgr == nil {
			deny(w, "Setup is unavailable.", 503)
			return
		}
		req, ok := skipRequest(w, r)
		if !ok {
			return
		}
		if req.Database == "" || req.Database == "all" {
			if len(mgr.Instances()) == 0 {
				jsonResponse(w, setupProgress("", nil, nil))
				return
			}
			deny(w, "Choose one database.", 400)
			return
		}
		inst := mgr.GetInstance(req.Database)
		if inst == nil {
			deny(w, "Choose a registered database.", 404)
			return
		}
		if inst.Pool == nil || !inst.SnapshotStatus().Connected {
			denyCode(w, "This database is unavailable.", "db_unavailable", 503)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		reg := bindCardRegistration(inst)
		if r.Method == http.MethodPost {
			if req.Key != reg.key || storeSkip(ctx, mgr, reg, req.Step) != nil {
				denyCode(w, "Could not confirm this skip. Refresh and try again.", "content_changed", 409)
				return
			}
		}
		v, err := readProgress(ctx, inst, control)
		if err != nil || !reg.current(mgr) {
			denyCode(w, "Could not read setup. Refresh and try again.", "db_unavailable", 503)
			return
		}
		if recoveryAdmin(r) {
			v.Key = reg.key
		}
		jsonResponse(w, v)
	}
}

func storeSkip(ctx context.Context, mgr *fleet.DatabaseManager, reg cardRegistration, step string) error {
	return mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		inst := reg.inst
		if _, err := op.ValidateReplacement(inst.Name, inst.Name, inst); err != nil {
			return err
		}
		if inst.RegistrationKey() != reg.key {
			return permission.ErrConflict
		}
		tag, err := inst.Pool.Exec(ctx, `/* pg_sage */ UPDATE sage.onboarding
   SET setup_skipped=CASE WHEN $2=ANY(setup_skipped) THEN setup_skipped
   ELSE array_append(setup_skipped,$2::text) END WHERE database_name=$1`, inst.Name, step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return permission.ErrUnavailable
		}
		return nil
	})
}

func readProgress(ctx context.Context, inst *fleet.DatabaseInstance,
	control *pgxpool.Pool) (setupView, error) {
	var skipped []string
	err := inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT setup_skipped FROM sage.onboarding
 WHERE database_name=$1`, inst.Name).Scan(&skipped)
	if err != nil {
		return setupView{}, err
	}
	done := map[string]bool{"connect": true}
	if inst.Executor != nil && inst.Executor.PermissionStore() != nil {
		p, err := inst.Executor.PermissionStore().Read(ctx)
		if err != nil {
			return setupView{}, err
		}
		done["permission"] = p.Source == "settings" && strings.HasPrefix(p.UpdatedBy, "user:")
		done["access"] = p.Level == permission.Watch
		if !done["access"] {
			done["access"], err = setupAccess(ctx, inst)
			if err != nil {
				return setupView{}, err
			}
		}
	}
	storage, err := backupStore(ctx, inst)
	if err != nil {
		return setupView{}, err
	}
	answer, err := storage.Read(ctx)
	if err != nil {
		return setupView{}, err
	}
	done["backup"] = answer.Who != ""
	if control != nil {
		var notified bool
		err = control.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
   SELECT FROM sage.notification_channels WHERE enabled AND test_passed_at IS NOT NULL
   AND (cardinality(databases)=0 OR $1=ANY(databases))) OR EXISTS(
   SELECT FROM sage.control_identity WHERE id=1 AND page_only_at IS NOT NULL)`,
			inst.Name).Scan(&notified)
		if err != nil {
			return setupView{}, err
		}
		done["reach"] = notified
	}
	return setupProgress(inst.Name, done, skipped), nil
}

// Setup checks ownership for all user tables on the actual acting pool.
// The executor checks each concrete statement again before approval.
func setupAccess(ctx context.Context, inst *fleet.DatabaseInstance) (bool, error) {
	pool := inst.ActionPool
	if pool == nil {
		pool = inst.Pool
	}
	var ok bool
	err := pool.QueryRow(ctx, `/* pg_sage */ SELECT NOT EXISTS (
 SELECT FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p','m') AND n.nspname NOT IN ('sage','information_schema')
 AND n.nspname !~ '^pg_' AND NOT (
 pg_catalog.pg_has_role(current_user,c.relowner,'USAGE')
 AND pg_catalog.has_schema_privilege(current_user,n.oid,'USAGE')
 AND pg_catalog.has_schema_privilege(current_user,n.oid,'CREATE')))`).Scan(&ok)
	return ok, err
}
