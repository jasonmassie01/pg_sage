package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/auth"
)

// The global visit endpoint predates per-member visits. Once a query was
// supplied even an unsupported store or malformed escape must stay here.
func scopedVisitRequest(w http.ResponseWriter, r *http.Request, store inboxSeenStore,
	now func() time.Time) bool {
	if r.URL.RawQuery == "" && !r.URL.ForceQuery {
		return false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	name := q.Get("database")
	if err != nil || len(q) != 1 || len(q["database"]) != 1 ||
		strings.Contains(r.URL.RawQuery, "&") || oneDatabase(name) == "" ||
		validateDatabaseParam(name) != nil {
		deny(w, "provide one database name", http.StatusBadRequest)
		return true
	}
	s, ok := store.(pgInboxSeen)
	if !ok || s.pool == nil || s.mgr == nil {
		deny(w, "database visits are unavailable", http.StatusServiceUnavailable)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	user := UserFromContext(ctx)
	if !allowVisit(w, ctx, user, name) {
		return true
	}
	var mark *visitMarkInput
	if now != nil {
		mark = readVisitMark(w, r, now().UTC())
		if mark == nil {
			return true
		}
	}
	out, err := s.databaseVisit(ctx, user, name, mark)
	switch {
	case err == nil:
		jsonResponse(w, out)
	case errors.Is(err, pgx.ErrNoRows):
		deny(w, "database not found", http.StatusNotFound)
	case errors.Is(err, errVisitChanged):
		deny(w, "database changed, refresh the Inbox", http.StatusConflict)
	default:
		deny(w, "database visit unavailable, try again", http.StatusServiceUnavailable)
	}
	return true
}

// Both methods need visibility. The viewer-write gate by itself only proves
// the right to update a personal bookmark. A write-role check would allow a
// user to mark a database hidden by their read grants.
func allowVisit(w http.ResponseWriter, ctx context.Context, user *auth.User, name string) bool {
	if visible, ok := visibleDatabasesFrom(ctx); ok && !allowNamedRead(w, name, visible) {
		return false
	}
	a := databaseAuthzFrom(ctx)
	if a == nil || user.Role == auth.RoleAdmin {
		return true
	}
	if a.grants == nil {
		writeGrantStoreUnavailable(w)
		return false
	}
	visible, scoped, err := a.visibleTo(ctx, user)
	if err != nil {
		writeGrantStoreUnavailable(w)
		return false
	}
	return !scoped || allowNamedRead(w, name, visible)
}

type databaseVisit struct {
	Database string     `json:"database"`
	ScopeID  string     `json:"scope_id"`
	Seen     *time.Time `json:"seen_at"`
}

type visitMarkInput struct {
	scope string
	at    time.Time
}

var (
	errVisitChanged = errors.New("the database visit scope has changed")
	visitIDFormat   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	visitTimeFormat = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:` +
		`[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

func readVisitMark(w http.ResponseWriter, r *http.Request, now time.Time) *visitMarkInput {
	typ, p, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if len(r.Header.Values("Content-Type")) != 1 || err != nil || typ != "application/json" ||
		p["charset"] != "" && !strings.EqualFold(p["charset"], "utf-8") {
		deny(w, "use application/json", http.StatusUnsupportedMediaType)
		return nil
	}
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		if mark := decodeVisitMark(dec, now); mark != nil {
			return mark
		}
	}
	deny(w, "provide one scope_id and an RFC 3339 seen_at no later than now", 400)
	return nil
}

// Token reads detect duplicate keys, including duplicate escaped spellings.
// An omitted or future timestamp never defaults to acknowledging newer work.
func decodeVisitMark(dec *json.Decoder, now time.Time) *visitMarkInput {
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	values := make(map[string]string, 2)
	for dec.More() {
		key, err := dec.Token()
		k, ok := key.(string)
		if err != nil || !ok || k != "scope_id" && k != "seen_at" {
			return nil
		}
		if _, found := values[k]; found {
			return nil
		}
		v, err := dec.Token()
		s, ok := v.(string)
		if err != nil || !ok {
			return nil
		}
		values[k] = s
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) ||
		!visitIDFormat.MatchString(values["scope_id"]) ||
		!visitTimeFormat.MatchString(values["seen_at"]) {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, values["seen_at"])
	if err != nil || at.Year() < 1 || at.After(now) {
		return nil
	}
	at = at.UTC().Truncate(time.Microsecond)
	if !at.After(time.Time{}) {
		return nil
	}
	return &visitMarkInput{scope: values["scope_id"], at: at}
}
