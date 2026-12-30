package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/provider"
	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/reach"
	"github.com/pg-sage/sidecar/internal/selfmonitor"
	"github.com/pg-sage/sidecar/internal/urgency"
)

var processBook atomic.Pointer[notify.Reserve]
var processSender atomic.Pointer[notify.Dispatcher]

func prepareReserve(control *pgxpool.Pool, d *notify.Dispatcher) *notify.Reserve {
	if shutdownCtx == nil || cfg == nil || control == nil {
		return nil
	}
	id := poolHostPort(control) + "/" + control.Config().ConnConfig.Database
	b, err := d.InstallReserve(cfg.DataDir, cfg.EncryptionKey, id)
	if err != nil {
		logWarn("reach", "Cannot open the sealed route book. Using current routes in memory only.")
		b, err = d.InstallReserve("", "", id)
		if err != nil {
			logError("reach", "Cannot start the emergency notification sender")
			return nil
		}
	}
	return b
}

func updateReach(inst *fleet.DatabaseInstance, s reach.Status) {
	inst.UpdateStatus(func(prev *fleet.InstanceStatus) {
		prev.Reach = s
		switch {
		case s.Down:
			prev.Connected = false
			prev.Error = s.Cause.Sentence(inst.Name)
		case s.Cause == "" || !s.Recovered.IsZero():
			prev.Connected = true
			prev.Error = ""
		}
	})
}

func reachEvent(name string, s reach.Status) notify.Event {
	subject := s.Cause.Sentence(name)
	body := "pg_sage has been trying since " + s.Since.UTC().Format("15:04 UTC") + "."
	kind := "incident_detected"
	data := map[string]any{"database": name, "signal": s.Cause.Signal(),
		"cause": string(s.Cause), "since": s.Since.UTC().Format(time.RFC3339Nano)}
	if !s.Closed && name != controlAlias && (s.Cause == reach.Refused || s.Cause == reach.Timeout) {
		level, _, _, why := urgency.Of(urgency.Signal{At: s.Checked,
			Fact: urgency.Unreachable{Since: s.Since}})
		data["urgency"] = string(level)
		body += " " + why
	}
	if name == controlAlias {
		subject = "pg_sage cannot reach its database for logins and settings."
	}
	if s.Closed {
		kind = "incident_resolved"
		subject = "pg_sage can reach " + name + " again."
		if name == controlAlias {
			subject = "The database for logins and settings answers again."
		}
		body = fmt.Sprintf("Contact was lost for %s.", s.Recovered.Sub(s.Since).Round(time.Second))
	}
	return notify.Event{
		Type: kind, Severity: "critical", DedupKey: "database_unreachable:" + name,
		Subject: subject, Body: body, Resolve: s.Closed,
		Data: data,
	}
}

func resumeReach(d *notify.Dispatcher, name string) *reach.Probe {
	e, ok := d.PendingReach(name)
	if !ok {
		return new(reach.Probe)
	}
	stamp, _ := e.Data["since"].(string)
	cause, _ := e.Data["cause"].(string)
	since, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return new(reach.Probe)
	}
	return reach.Resume(since, reach.Cause(cause))
}

func (rt *databaseRuntime) startReach() {
	p := rt.controlPool()
	if p == nil || rt.inst == nil {
		return
	}
	if w := selfmonitor.WatchWrites(rt.spec.Pool); w != nil {
		rt.start(func() { rt.watchWritePressure(w) })
	}
	switch provider.Canonical(rt.provider) {
	case provider.Neon, provider.Lakebase:
		// Polling a sleeping database would defeat automatic suspension.
		return
	}
	if rt.rca != nil {
		rt.start(rt.watchCopyWaits)
		rt.start(rt.watchBacklog)
	}
	// Login ownership is fixed for this registration. Never follow a process
	// pool replacement from a retired worker that is still draining.
	isLogin := rt.spec.Pool != nil && rt.spec.Pool == pool
	rt.start(func() { rt.watchReach(p, isLogin) })
}

func (rt *databaseRuntime) watchReach(p *pgxpool.Pool, isLogin bool) {
	probe := resumeReach(rt.dispatcher, rt.spec.Name)
	if rt.spec.Pool != p {
		defer reach.Bind(rt.spec.Pool, probe)()
	}
	leader := currentFleetLeader().IsLeader()
	prior, pending := rt.dispatcher.PendingReach(rt.spec.Name)
	restored := notify.ReachNames(prior)
	if pending && len(restored) == 0 {
		restored = []string{rt.spec.Name}
	}
	member := outages.join(poolHostPort(rt.spec.Pool), rt.spec.Name, restored)
	defer member.leave()
	var history *rca.Incident
	probe.Run(rt.ctx, p, func(s reach.Status) {
		updateReach(rt.inst, s)
		if isLogin && (s.Cause == "" || s.Down || s.Open) {
			poolHealth.record(!s.Down)
		}
		if !s.Open && !s.Closed && s.Cause == "" {
			leader = currentFleetLeader().IsLeader()
			if isLogin {
				rememberReachLeader(leader)
			}
		}
		if !leader {
			return
		}
		member.observe(s, rt.sendReach)
		if s.Closed {
			history = rca.NewOutageRecord(rt.spec.Name, s)
		}
		if history != nil && !s.Down {
			ctx, cancel := context.WithTimeout(rt.ctx, 2*time.Second)
			err := rca.ArchiveOutage(ctx, p, history)
			cancel()
			if err == nil {
				history = nil
			} else {
				logWarn("reach", "Could not record recovery for %q", rt.spec.Name)
			}
		}
	})
}

func (rt *databaseRuntime) sendReach(event notify.Event) bool {
	if rt.dispatcher == nil {
		return false
	}
	ctx, done := context.WithTimeout(rt.ctx, 3*time.Second)
	defer done()
	result, err := rt.dispatcher.Submit(ctx, event)
	if err != nil {
		logWarn("reach", "Could not queue the reachability alert for %q", rt.spec.Name)
	}
	return err == nil && (event.Resolve || result.Enqueued+result.Delivered+result.Suppressed > 0)
}
