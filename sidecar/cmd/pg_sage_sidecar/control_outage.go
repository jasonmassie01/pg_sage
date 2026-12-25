package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/reach"
	"github.com/pg-sage/sidecar/internal/sagepool"
)

// This scope cannot collide with a configured database name. Database-scoped
// destinations do not receive control-plane messages.
const controlAlias = "(login store)"

func (h *startingHandler) serveReach(w http.ResponseWriter, r *http.Request, read bool) bool {
	since := h.away.Load()
	if !h.waiting.Load() {
		since = nil
	}
	if read && r.URL.Path == "/api/v1/reachability" {
		body := map[string]any{"state": "starting"}
		if since != nil {
			body = map[string]any{"state": "unreachable", "since": since.UTC(), "retry_in_s": 10}
		}
		_ = json.NewEncoder(w).Encode(body)
		return true
	}
	if since == nil || r.Method != "POST" || r.URL.Path != "/api/v1/auth/login" {
		return false
	}
	w.Header().Set("Retry-After", "10")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": "own_store_away", "retry_after": 10,
		"error": "pg_sage cannot reach its database since " + since.UTC().Format("15:04 UTC") +
			". Your password was not checked."})
	return true
}

type startupWatch struct {
	since   time.Time
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

func (w *startupWatch) stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
	}
	startupPage.away.Store(nil)
}

// The regular connection loop owns retries. This observer never makes an
// extra connection or discovers a replacement control database.
func (w *startupWatch) wait(dsn, alias string, err error) {
	if w.started {
		return
	}
	w.started = true
	startupPage.away.Store(&w.since)
	if cfg.DataDir == "" || cfg.EncryptionKey == "" || dsn == "" {
		return
	}
	base, parseErr := sagepool.ParseConfig(dsn)
	if parseErr != nil {
		return
	}
	c := base.ConnConfig
	scope := net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))) + "/" + c.Database
	if alias == "" {
		alias = config.StandaloneAlias(c.Database)
	}
	d := notify.NewDefaultDispatcher(nil, notificationTargetPolicy(), logStructuredWrapper)
	d.SetPublicURL(cfg.API.PublicURL)
	book, openErr := d.InstallReserve(cfg.DataDir, cfg.EncryptionKey, scope)
	if openErr != nil {
		logWarn("reach", "Cannot open the sealed outage routes while waiting for the login database.")
		return
	}
	if cfg.FleetLearning.LeaderLeaseSeconds > 0 && !book.WasLeader() {
		return
	}
	s := reach.Status{Since: w.since, Cause: reach.Classify(err), Open: true, Down: true}
	if s.Cause == "" {
		s.Cause = reach.Unknown
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.done = make(chan struct{})
	go w.deliver(ctx, d, book, alias, s)
}

func (w *startupWatch) deliver(ctx context.Context, d *notify.Dispatcher, book *notify.Reserve,
	alias string, s reach.Status) {
	defer close(w.done)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Until(w.since.Add(20 * time.Second))):
	}
	if _, pending := d.PendingReach(alias); !pending {
		book.QueueNotice(reachEvent(alias, s), nil)
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		book.Flush(ctx, time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Poll only the separate metadata store. A monitored database has its own
// probe and an independent incident for each period of lost contact.
func observeControl(ctx context.Context, probe *reach.Probe) {
	leader, notified := currentFleetLeader().IsLeader(), false
	var d *notify.Dispatcher
	probe.Run(ctx, pool, func(s reach.Status) {
		if s.Cause == "" || s.Down || s.Open {
			poolHealth.record(!s.Down)
		}
		if d == nil {
			d = processSender.Load()
			if d == nil {
				return
			}
			if previous := resumeReach(d, controlAlias).Last(); previous.Open && !s.Open {
				probe.Restore(previous.Since, previous.Cause)
				return
			}
		}
		if !s.Open && !s.Closed && s.Cause == "" {
			leader = currentFleetLeader().IsLeader()
			rememberReachLeader(leader)
		}
		if !leader || (!s.Closed && (!s.Open || !s.Down || notified)) {
			return
		}
		step, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		res, err := d.Submit(step, reachEvent(controlAlias, s))
		if err != nil {
			logWarn("reach", "Could not queue the login database outage message.")
		}
		notified = !s.Closed && err == nil && res.Enqueued+res.Delivered+res.Suppressed > 0
	})
}

func rememberReachLeader(leader bool) {
	if currentFleetLeader() == nil && cfg != nil && cfg.FleetLearning.LeaderLeaseSeconds > 0 {
		return
	}
	if b := processBook.Load(); b != nil {
		b.RememberLeader(leader)
	}
}
