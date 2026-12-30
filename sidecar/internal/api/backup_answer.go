package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/backup"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/drill"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/permission"
)

const (
	backupPath   = "/api/v1/databases/{db}/backup"
	diskSizePath = "/api/v1/databases/{db}/disk-size"
)

type backupEdit struct {
	backup.Edit
	Key   string `json:"registration_key"`
	Host  *bool  `json:"host"`
	Bytes *int64 `json:"bytes"`
}

func parseBackup(raw []byte, disk bool) (backupEdit, error) {
	var p backupEdit
	var keys map[string]json.RawMessage
	bad := backup.Invalid("Refresh, then send a single answer with the current version.")
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) || d.Decode(&p) != nil ||
		json.Unmarshal(raw, &keys) != nil || keys["version"] == nil || p.Version < 0 || p.Key == "" {
		return p, bad
	}
	for k, v := range keys {
		if string(v) == "null" || k != strings.ToLower(k) {
			return p, bad
		}
	}
	answer := p.Who != nil || p.Note != nil || p.TestedOn != nil || p.RemindMonths != nil
	if disk {
		if answer || (p.Host == nil) == (p.Bytes == nil) {
			return p, bad
		}
		p.DiskBytes, p.DiskHost = p.Bytes, p.Host
	} else if !answer || p.Host != nil || p.Bytes != nil {
		return p, bad
	}
	return p, nil
}

func recoveryAdmin(r *http.Request) bool {
	u := UserFromContext(r.Context())
	return u != nil && u.ID > 0 && u.Role == "admin" && earned.CheckHumanApprover(cardApprover(r)) == nil
}

func backupHandler(mgr *fleet.DatabaseManager, reads drillReads) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		edit := r.Method == http.MethodPut
		admin := recoveryAdmin(r)
		if edit && !admin {
			denyCode(w, "Sign in as an administrator.", "human_approval_required", 403)
			return
		}
		var inst *fleet.DatabaseInstance
		if mgr != nil {
			inst = mgr.GetInstance(r.PathValue("db"))
		}
		if inst == nil || inst.Name == "all" {
			denyCode(w, "Select one database.", "unknown_database", 404)
			return
		}
		reg := bindCardRegistration(inst)
		ctx, cancel := context.WithTimeout(r.Context(), drillReadTimeout)
		defer cancel()
		now := reads.clock().UTC()
		a, err := readOrSaveBackup(ctx, w, r, mgr, reg, now)
		if err != nil {
			backupFailure(w, err)
			return
		}
		out := reads.backupView(ctx, reg, a, admin, now)
		if !reg.current(mgr) {
			backupFailure(w, backup.ErrConflict)
			return
		}
		jsonResponse(w, out)
	}
}

func backupStore(ctx context.Context, inst *fleet.DatabaseInstance) (backup.Store, error) {
	var s *permission.Store
	if inst.Executor != nil {
		s = inst.Executor.PermissionStore()
	}
	if s == nil {
		s = permission.NewStore(inst.Pool, inst.Pool, inst.Name, "")
	}
	return backup.Bind(ctx, s, inst.Name)
}

func readOrSaveBackup(ctx context.Context, w http.ResponseWriter, r *http.Request,
	mgr *fleet.DatabaseManager, reg cardRegistration, now time.Time) (backup.Answer, error) {
	if r.Method == http.MethodGet {
		s, err := backupStore(ctx, reg.inst)
		if err != nil {
			return backup.Answer{}, err
		}
		return s.Read(ctx)
	}
	var row backup.Answer
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		return row, backup.Invalid("Could not read that answer.")
	}
	edit, err := parseBackup(raw, strings.HasSuffix(r.URL.Path, "/disk-size"))
	if err != nil {
		return row, err
	}
	if edit.Key != reg.key {
		return row, backup.ErrConflict
	}
	actor := "user:" + strconv.FormatInt(int64(UserFromContext(ctx).ID), 10)
	err = mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		name := reg.inst.Name
		if _, err := op.ValidateReplacement(name, name, reg.inst); err != nil ||
			reg.inst.RegistrationKey() != reg.key {
			return backup.ErrConflict
		}
		s, err := backupStore(ctx, reg.inst)
		if err != nil {
			return err
		}
		if edit.Bytes != nil {
			var used int64
			err = reg.inst.Pool.QueryRow(ctx,
				"/* pg_sage */ SELECT pg_database_size(current_database())").Scan(&used)
			if err != nil {
				return err
			}
			if *edit.Bytes <= used {
				return backup.Invalid("Enter more than the current database size.")
			}
		}
		row, err = s.Save(ctx, edit.Edit, actor, now)
		return err
	})
	return row, err
}

func backupFailure(w http.ResponseWriter, err error) {
	var invalid backup.Invalid
	switch {
	case errors.As(err, &invalid):
		denyCode(w, invalid.Error(), "invalid_request", 400)
	case errors.Is(err, backup.ErrConflict):
		denyCode(w, backup.ErrConflict.Error(), "answer_changed", 409)
	default:
		denyCode(w, "Could not confirm the backup details. Refresh before trying again.",
			"unavailable", 503)
	}
}

type recoveryReply struct {
	backup.Answer
	backup.State
	Database        string      `json:"database"`
	RegistrationKey string      `json:"registration_key,omitempty"`
	CanEdit         bool        `json:"can_edit"`
	Seen            backup.Seen `json:"seen"`
	Compare         []string    `json:"compare,omitempty"`
	CanTest         bool        `json:"can_test"`
	Running         bool        `json:"running"`
	Hint            string      `json:"hint,omitempty"`
}

func (d drillReads) backupView(ctx context.Context, reg cardRegistration,
	a backup.Answer, admin bool, now time.Time) recoveryReply {
	inst := reg.inst
	out := recoveryReply{Answer: a, Database: inst.Name, CanEdit: admin && reg.key != ""}
	in := backup.Input{Answer: a}
	if d.cfg != nil {
		config.RLockForHotReload()
		in.MaxAge = d.cfg.Backup.MaxAge()
		if d.cfg.Backup.ExternalSource != "" {
			out.Hint = "An external backup tool is configured."
		}
		out.CanTest = admin && d.start != nil && (d.cfg.Drill.Command.Configured() ||
			d.cfg.Clone.Provider != "" && d.cfg.Clone.Provider != "none")
		config.RUnlockForHotReload()
	}
	_, status, err := d.read(ctx, inst, 1, now)
	in.Offline = err != nil
	in.Failed = status.Status == drill.RecoverFailed
	if status.LastPass != nil {
		in.LastPass = status.LastPass.FinishedAt
	}
	if inst.Pool != nil {
		out.Seen, err = in.Observe(ctx, inst.Pool, inst.Name)
		in.Offline = in.Offline || err != nil
	}
	out.State = backup.Judge(in, now)
	if !admin {
		out.Note = ""
		return out
	}
	out.RegistrationKey = reg.key
	if d.start != nil {
		out.Running = d.start.Running(inst)
	}
	if inst.Pool != nil {
		out.Compare, err = backup.Comparison(ctx, inst.Pool)
		if err != nil {
			out.Hint = "Could not list tables. Choose a familiar table on the restored copy."
		}
	}
	return out
}
