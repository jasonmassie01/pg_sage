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

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/copies"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
)

func parseCopy(raw []byte) (copies.Key, bool) {
	var k copies.Key
	var fields map[string]string
	if len(raw) > 2048 || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		json.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		return k, false
	}
	k.Kind, k.Name, k.Addr = fields["kind"], fields["name"], fields["addr"]
	return k, k.Valid()
}

func retireCopyHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		_, token := mcp.PrincipalFromContext(r.Context())
		if token || u == nil || u.Role != auth.RoleAdmin || u.ID <= 0 {
			denyCode(w, "An administrator must confirm this.", "forbidden", 403)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 2049))
		k, ok := parseCopy(raw)
		if err != nil || !ok {
			denyCode(w, "Choose the exact copy from the issue.", "invalid_request", 400)
			return
		}
		db := r.PathValue("db")
		if db == "" || db == "all" || mgr == nil {
			denyCode(w, "Select one database.", "not_found", 404)
			return
		}
		inst := mgr.GetInstance(db)
		if inst == nil || inst.Pool == nil {
			denyCode(w, "Database unavailable.", "not_found", 404)
			return
		}
		reg := bindCardRegistration(inst)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		err = mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
			if _, err := op.ValidateReplacement(db, db, inst); err != nil || inst.RegistrationKey() != reg.key {
				return copies.ErrChanged
			}
			return copies.Retire(ctx, inst.Pool, k, "user:"+strconv.Itoa(u.ID))
		})
		switch {
		case errors.Is(err, copies.ErrNotFound):
			denyCode(w, "Copy not found.", "not_found", 404)
		case errors.Is(err, copies.ErrChanged):
			denyCode(w, "Copy or database changed. Refresh the issue.", "content_changed", 409)
		case err != nil:
			denyCode(w, "Could not recheck the copy. Try again.", "unavailable", 503)
		default:
			writeJSONStatus(w, 200, map[string]string{"database": db, "answer": "removed"})
		}
	}
}
