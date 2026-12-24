package api

import (
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
)

type loginSlot struct {
	limiter *loginRateLimiter
	key     string
	when    time.Time
}

func (s *loginSlot) reserve() time.Duration {
	if loginRateLimitDisabled {
		return 0
	}
	var wait time.Duration
	s.when, wait = s.limiter.reserveSlot(s.key)
	return wait
}

func (s loginSlot) refund() {
	if !s.when.IsZero() {
		s.limiter.refund(s.key, s.when)
	}
}

func (s loginSlot) reset() {
	if !s.when.IsZero() {
		s.limiter.reset(s.key)
	}
}

type loginAttempt struct {
	client, email string
	slots         []loginSlot
	wait          time.Duration
}

func newLoginAttempt(client, email string) *loginAttempt {
	return &loginAttempt{client: client, email: auth.NormalizeEmail(email)}
}

// A browser is known only after matching this user's digest in the store.
// All three limits include in-flight requests. Partial reservations never
// count as failures if any other limit prevents the password check.
func (a *loginAttempt) reserve(known string) bool {
	client := a.client
	if known != "" {
		client = "known:" + known
	}
	a.slots = []loginSlot{
		{limiter: loginFailureBudget, key: client},
		{limiter: loginLimiter, key: "sign-in:" + client + "|" + a.email},
	}
	if known == "" {
		a.slots = append(a.slots, loginSlot{limiter: loginAddressBudget, key: a.email})
	}
	for i := range a.slots {
		if a.wait = a.slots[i].reserve(); a.wait > 0 {
			a.refund()
			return false
		}
	}
	return true
}

func (a *loginAttempt) refund() {
	for _, s := range a.slots {
		s.refund()
	}
}

func (a *loginAttempt) succeeded() {
	// Success clears only this client's failures for the specific address.
	a.slots[1].reset()
	a.slots[0].refund()
	if len(a.slots) > 2 {
		a.slots[2].refund()
	}
}

func loginLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	seconds := max(1, int((wait+time.Second-1)/time.Second))
	retryProblem(w, r, "too_many_tries", seconds, nil)
}
