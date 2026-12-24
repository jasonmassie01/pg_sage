package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

var (
	ErrDatabasePassword   = errors.New("PostgreSQL refused the role or password. Check both and try again")
	ErrDatabaseConnection = errors.New("database connection failed")
)

func writePreparationError(w http.ResponseWriter, err error) bool {
	var blocked previewError
	if errors.As(err, &blocked) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(blocked.result)
		return true
	}
	var pg *pgconn.PgError
	status := http.StatusUnprocessableEntity
	var code, message string
	switch {
	case errors.Is(err, ErrDatabasePassword):
		code, message = "password_refused", ErrDatabasePassword.Error()+"."
	case errors.Is(err, ErrDatabaseConnection):
		code, message = "connection_failed", "Could not connect. Check the server, port, database and TLS."
	case errors.Is(err, fleet.ErrInstanceConflict) ||
		errors.As(err, &pg) && pg.Code == "23505":
		status = http.StatusConflict
		code, message = "database_exists", "A database with that name is already registered."
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
	return true
}

func managedResponse(w http.ResponseWriter, rec store.DatabaseRecord, background bool, status int) {
	reply := dbRecordToMap(rec)
	if background {
		status = http.StatusAccepted
		reply["phase"] = "preparing"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	jsonResponse(w, reply)
}
