package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/migration/validation"
)

const validationPath = "/api/v1/migrations/validation"

type validationRequest struct {
	Database string `json:"database"`
	SQL      string `json:"sql"`
	Proof    string `json:"proof"`
}

var validationStamp = regexp.MustCompile(`^[a-f0-9]{64}$`)

func readValidation(w http.ResponseWriter, r *http.Request) (validationRequest, bool) {
	var req validationRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, migrationLintMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || req.Database == "" || req.Database == "all" ||
		validateDatabaseParam(req.Database) != nil || !validationStamp.MatchString(req.Proof) ||
		len(req.SQL) > migration.MaxReviewBytes {
		return validationRequest{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return validationRequest{}, false
	}
	_, ok := validation.Parse(req.SQL)
	return req, ok
}

type proposeCheck func(context.Context, string, string, string, int) (int, error)

func liveValidation(mgr *fleet.DatabaseManager) proposeCheck {
	return func(ctx context.Context, db, sql, proof string, userID int) (int, error) {
		if mgr == nil {
			return 0, executor.ErrValidationUnavailable
		}
		inst, err := mgr.ActionTarget(db)
		if err != nil || inst.Executor == nil || inst.Name != db {
			return 0, executor.ErrValidationUnavailable
		}
		return inst.Executor.ProposeValidation(ctx, sql, proof, userID)
	}
}

// An operator asks for a card. The existing reviewed approval is a separate action.
func validationHandler(propose proposeCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user := UserFromContext(r.Context())
		if user == nil || user.ID <= 0 {
			deny(w, "authentication required", http.StatusUnauthorized)
			return
		}
		req, ok := readValidation(w, r)
		if !ok {
			deny(w, "Check one named constraint against one database first.", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		id, err := propose(ctx, req.Database, req.SQL, req.Proof, user.ID)
		switch {
		case errors.Is(err, executor.ErrValidationChanged):
			deny(w, "The constraint changed. Check the migration again.", http.StatusConflict)
		case errors.Is(err, executor.ErrValidationUnavailable):
			deny(w, "This database cannot accept the request now.", http.StatusUnprocessableEntity)
		case err != nil || id <= 0:
			deny(w, "Request not confirmed. Check Changes before retrying.", http.StatusServiceUnavailable)
		default:
			writeJSONStatus(w, http.StatusCreated, struct {
				Database string `json:"database"`
				QueueID  int    `json:"queue_id"`
			}{req.Database, id})
		}
	}
}
