package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/reach"
)

type rememberedSession struct {
	user auth.User
	last time.Time
}

// A middleware instance belongs to exactly one session store. Entries
// support only two fixed replies. No cached request reaches the router.
type sessionMemory struct {
	mu      sync.Mutex
	entries map[[32]byte]rememberedSession
}

func (m *sessionMemory) remember(token string, user auth.User, now time.Time) {
	if token == "" || !user.SessionExpires.After(now) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = make(map[[32]byte]rememberedSession)
	}
	key := sha256.Sum256([]byte(token))
	if _, ok := m.entries[key]; !ok && len(m.entries) >= 1000 {
		var oldest [32]byte
		var at time.Time
		for k, v := range m.entries {
			if at.IsZero() || v.last.Before(at) {
				oldest, at = k, v.last
			}
		}
		delete(m.entries, oldest)
	}
	m.entries[key] = rememberedSession{user, now}
}

func (m *sessionMemory) forget(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, sha256.Sum256([]byte(token)))
}

func (m *sessionMemory) reply(w http.ResponseWriter, r *http.Request, token string,
	s reach.Status, now time.Time) {
	w.Header().Set("Cache-Control", "private, no-store")
	m.mu.Lock()
	entry, ok := m.entries[sha256.Sum256([]byte(token))]
	m.mu.Unlock()
	if ok && !now.Before(entry.user.SessionExpires) {
		deny(w, "session invalid or expired", http.StatusUnauthorized)
		return
	}
	if ok && r.Method == http.MethodGet && s.Down &&
		!entry.last.Before(s.Since.Add(-15*time.Minute)) && now.Before(s.Since.Add(12*time.Hour)) {
		switch r.URL.Path {
		case "/api/v1/auth/me":
			ctx := context.WithValue(r.Context(), userContextKey, &entry.user)
			meHandler().ServeHTTP(w, r.WithContext(ctx))
			return
		case "/api/v1/home":
			if !entry.user.MustChangePassword {
				jsonResponse(w, homeSnapshot{State: "cant_tell",
					Sentence: outageSentence(r, s, "") + " Your app may be down too. pg_sage keeps trying.",
					AsOf:     now, Counts: map[string]int{}, Databases: []homeStatus{}})
				return
			}
		}
	}
	outageProblem(w, r, s, "")
}
