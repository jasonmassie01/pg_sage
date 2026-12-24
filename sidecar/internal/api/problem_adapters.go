package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// deny keeps precise field diagnostics for existing clients. The status
// supplies the common code unless the handler has a more specific reason.
func deny(w http.ResponseWriter, message string, status int) {
	code := ""
	if status == 404 && (message == "database not found" || message == "unknown database") {
		code = "unknown_database"
	}
	denyCode(w, message, code, status)
}

// denyCode also supports domain-specific codes that clients already use.
// The problem writer and the HTTP boundary share the same completion rule.
func denyCode(w http.ResponseWriter, message, code string, status int) {
	fields := map[string]json.RawMessage{
		"error": problemValue(message), "code": problemValue(code),
	}
	ref, _ := completeProblem(fields, status, w.Header())
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") != "private, no-store" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(fields); err != nil {
		slog.Warn("api problem not written", "ref", ref, "error", err)
	}
}
