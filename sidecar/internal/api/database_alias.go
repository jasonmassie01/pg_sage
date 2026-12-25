package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

type aliasRepair struct {
	PreviousName *string   `json:"previous_name"`
	UpdatedAt    time.Time `json:"updated_at"`
	Name         string    `json:"name"`
	KeepOffline  bool      `json:"keep_offline"`
}

// An alias repair is a distinct request on the existing admin-only PUT.
// Never merge it with the normal connection, credentials or policy edit.
func managedUpdateInput(w http.ResponseWriter, r *http.Request,
	deps *DatabaseDeps, id int) *dbCreateRequest {
	var raw json.RawMessage
	dec := json.NewDecoder(r.Body)
	var req struct {
		dbCreateRequest
		Repair json.RawMessage `json:"alias_repair"`
	}
	if dec.Decode(&raw) != nil || dec.Decode(&struct{}{}) != io.EOF ||
		json.Unmarshal(raw, &req) != nil {
		deny(w, "invalid request body", http.StatusBadRequest)
		return nil
	}
	if req.Repair != nil {
		repairManagedAlias(w, r, deps, id, raw)
		return nil
	}
	if err := config.ValidateDatabaseName(req.Name); err != nil {
		deny(w, err.Error(), http.StatusBadRequest)
		return nil
	}
	return &req.dbCreateRequest
}

func repairManagedAlias(w http.ResponseWriter, r *http.Request,
	deps *DatabaseDeps, id int, raw []byte) {
	var body struct {
		Repair aliasRepair `json:"alias_repair"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if id <= 0 || strconv.Itoa(id) != r.PathValue("id") ||
		!unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		dec.Decode(&body) != nil || body.Repair.PreviousName == nil || !body.Repair.KeepOffline {
		deny(w, "provide only the alias repair and confirm keep_offline", http.StatusBadRequest)
		return
	}
	change := body.Repair
	if err := config.ValidateDatabaseName(change.Name); err != nil {
		deny(w, err.Error(), http.StatusBadRequest)
		return
	}
	var rec *store.DatabaseRecord
	write := func(op *fleet.LifecycleMutation) error {
		if op != nil && (op.CurrentByDatabaseID(id) != nil ||
			op.ValidateRegistration(change.Name) != nil) {
			return store.ErrAliasConflict
		}
		var err error
		rec, err = deps.Store.RepairAlias(r.Context(), id, *change.PreviousName,
			change.Name, change.UpdatedAt)
		return err
	}
	var err error
	if deps.Fleet != nil {
		err = deps.Fleet.WithLifecycle(r.Context(), write)
	} else {
		err = write(nil)
	}
	switch {
	case errors.Is(err, store.ErrAliasConflict):
		deny(w, store.ErrAliasConflict.Error(), http.StatusConflict)
	case err != nil:
		if !writeDatabaseInputError(w, err) {
			internalError(w, r, "repair registration alias", err)
		}
	default:
		jsonResponse(w, dbRecordToMap(*rec))
	}
}
