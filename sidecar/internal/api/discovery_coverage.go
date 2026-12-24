package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// Discovery diagnostics can contain connection metadata. Expose only whether
// a failure occurred, never a PostgreSQL or source error.
func discoveryErrorText(raw string) string {
	if raw == "" {
		return ""
	}
	return "Discovery failed. Check the source and the sidecar log."
}

func observeAdmin(ctx context.Context) bool {
	u := UserFromContext(ctx)
	_, scoped := visibleDatabasesFrom(ctx)
	return !scoped && u != nil && u.Role == auth.RoleAdmin
}

// Return false only for the ordinary Discovered list.
func serveDiscoveryCoverage(w http.ResponseWriter, r *http.Request,
	reader fleet.ObserveReader) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil && !q.Has("view") && !q.Has("registration_id") {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if !observeAdmin(r.Context()) {
		deny(w, "full fleet administration required", http.StatusForbidden)
		return true
	}
	id, valid := parseCoverageID(q)
	if err != nil || !valid {
		deny(w, "use view=coverage and an optional registration_id", http.StatusBadRequest)
		return true
	}
	got, err := fleet.ReadObserveCoverage(r.Context(), reader, id, time.Now().UTC())
	if err != nil {
		deny(w, "fleet visit records are unavailable", http.StatusServiceUnavailable)
		return true
	}
	if id != 0 && len(got.Members) == 0 {
		deny(w, "registration not found", http.StatusNotFound)
		return true
	}
	jsonResponse(w, got)
	return true
}

func parseCoverageID(q url.Values) (int64, bool) {
	if len(q["view"]) != 1 || q.Get("view") != "coverage" {
		return 0, false
	}
	if !q.Has("registration_id") {
		return 0, len(q) == 1
	}
	id, ok := parseRegistrationID(q)
	return id, ok && len(q) == 2
}

func parseRegistrationID(q url.Values) (int64, bool) {
	raw := q.Get("registration_id")
	id, err := strconv.ParseInt(raw, 10, 32)
	return id, len(q["registration_id"]) == 1 && err == nil && id > 0 &&
		strconv.FormatInt(id, 10) == raw
}

// A malformed precondition must never fall through to a legacy write.
func discoveryPrecondition(r *http.Request) (*int64, bool) {
	if r.URL.RawQuery == "" {
		return nil, true
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	id, ok := parseRegistrationID(q)
	return &id, err == nil && ok && len(q) == 1
}
