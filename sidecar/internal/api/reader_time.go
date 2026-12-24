package api

import (
	"context"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/words"
)

type readerZoneKey struct{}

func installTimezone(mgr *fleet.DatabaseManager) string {
	if mgr != nil && mgr.Config() != nil {
		return mgr.Config().Alerting.Timezone
	}
	return "UTC"
}

// The chosen zone affects sentences only. Database timestamps, retry
// decisions and the public API's structured times stay unchanged.
func withReaderZone(r *http.Request, mgr *fleet.DatabaseManager) context.Context {
	loc := readerZone(r, installTimezone(mgr))
	return context.WithValue(r.Context(), readerZoneKey{}, loc)
}

func readerZone(r *http.Request, fallback string) *time.Location {
	for _, zone := range []string{r.URL.Query().Get("tz"), fallback} {
		if len(zone) > 0 && len(zone) <= 64 && zone != "Local" {
			if loc, err := time.LoadLocation(zone); err == nil {
				return loc
			}
		}
	}
	return time.UTC
}

func readerTime(ctx context.Context, t time.Time) time.Time {
	if loc, ok := ctx.Value(readerZoneKey{}).(*time.Location); ok && loc != nil {
		return t.In(loc)
	}
	return t.UTC()
}

func chatTime(ch notify.Channel, at time.Time) string {
	if ch.Type == "slack" {
		return words.SlackTime(at)
	}
	return words.AlertTime(at, ch.QuietTZ)
}
