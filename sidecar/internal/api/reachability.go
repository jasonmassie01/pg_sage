package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/reach"
)

func reachabilityHandler(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		s := reach.Snapshot(pool)
		switch {
		case s.Down:
			jsonResponse(w, map[string]any{"state": "unreachable", "since": s.Since.UTC(),
				"retry_in_s": int(reach.Retry / time.Second)})
		case s.Checked.IsZero():
			jsonResponse(w, map[string]string{"state": "starting"})
		default:
			jsonResponse(w, map[string]string{"state": "ok"})
		}
	}
}

func whenReachable(pool *pgxpool.Pool, zone string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s := reach.Snapshot(pool); s.Down {
			outageProblem(w, r, s, zone)
			return
		}
		next(w, r)
	}
}

func outageSentence(r *http.Request, s reach.Status, fallback string) string {
	loc := readerZone(r, fallback)
	return "pg_sage cannot reach its database since " + s.Since.In(loc).Format("15:04 MST") + "."
}

func outageProblem(w http.ResponseWriter, r *http.Request, s reach.Status, zone string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "5")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	message := outageSentence(r, s, zone)
	if r.URL.Path == "/api/v1/auth/login" {
		message += " Your password was not checked."
	}
	jsonResponse(w, map[string]any{
		"code": "own_store_away", "error": message, "ref": problemRef(),
		"retry_after": 5, "fix": "Wait five seconds, then try again.",
	})
}
