package main

import (
	"slices"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/reach"
)

var outages reachGroups

type reachGroups struct {
	sync.Mutex
	servers map[string]map[string]*reachMember
}

type reachMember struct {
	groups     *reachGroups
	host, name string
	latest     reach.Status
	group      *reachBatch
}

type reachBatch struct {
	names         []string
	first         reach.Status
	pending       map[string]bool
	sent, sending bool
}

func (g *reachGroups) join(host, db string, restored []string) *reachMember {
	g.Lock()
	defer g.Unlock()
	if g.servers == nil {
		g.servers = map[string]map[string]*reachMember{}
	}
	members := g.servers[host]
	if members == nil {
		members = map[string]*reachMember{}
		g.servers[host] = members
	}
	m := &reachMember{groups: g, host: host, name: db}
	if old := members[db]; old != nil {
		m.group = old.group
	}
	members[db] = m
	if slices.Contains(restored, db) {
		for _, n := range restored {
			if other := members[n]; other != nil && other.group != nil {
				m.group = other.group
				return m
			}
		}
		m.group = newReachBatch(restored, reach.Status{})
		m.group.sent = true
	}
	return m
}

func newReachBatch(names []string, first reach.Status) *reachBatch {
	b := &reachBatch{names: slices.Clone(names), first: first, pending: map[string]bool{}}
	slices.Sort(b.names)
	for _, n := range names {
		b.pending[n] = true
	}
	return b
}

func (m *reachMember) leave() {
	g := m.groups
	g.Lock()
	defer g.Unlock()
	members := g.servers[m.host]
	if members[m.name] != m {
		return
	}
	if m.group != nil {
		delete(m.group.pending, m.name)
	}
	delete(members, m.name)
	if len(members) == 0 {
		delete(g.servers, m.host)
	}
}

// Only a shared loss of contact belongs to a server-wide outage. An ACL,
// password failure, missing database or connection limit keeps its own advice.
func canGroup(c reach.Cause) bool {
	switch c {
	case reach.Refused, reach.Address, reach.Timeout, reach.Starting:
		return true
	}
	return false
}

func (m *reachMember) collect(members map[string]*reachMember) *reachBatch {
	first := m.latest
	if !first.Open {
		return nil
	}
	names := []string{m.name}
	if canGroup(first.Cause) {
		for n, other := range members {
			s := other.latest
			if n == m.name || other.group != nil || !s.Open || !canGroup(s.Cause) {
				continue
			}
			if s.Since.Before(first.Since) && m.latest.Since.Sub(s.Since) <= 30*time.Second {
				first = s
			}
		}
		for n, other := range members {
			s := other.latest
			if n != m.name && other.group == nil && s.Open && canGroup(s.Cause) &&
				!s.Since.Before(first.Since) && s.Since.Sub(first.Since) <= 30*time.Second {
				names = append(names, n)
			}
		}
		if len(names) < len(members) && m.latest.Checked.Sub(first.Since) < 30*time.Second {
			return nil
		}
	}
	b := newReachBatch(names, first)
	for _, n := range names {
		members[n].group = b
	}
	return b
}

func (m *reachMember) observe(status reach.Status, send func(notify.Event) bool) {
	g := m.groups
	g.Lock()
	defer g.Unlock()
	members := g.servers[m.host]
	if members[m.name] != m {
		return
	}
	m.latest = status
	b := m.group
	if b == nil {
		b = m.collect(members)
	}
	if b == nil {
		return
	}
	b.observeMember(m.name, status)
	closing := len(b.pending) == 0
	if b.sending || b.sent && !closing {
		return
	}
	if !b.sent && closing {
		b.release(members)
		return
	}
	s := b.first
	if closing {
		s.Closed = true
		s.Recovered = status.Recovered
	}
	event := reachEvent(m.name, s)
	if len(b.names) > 1 {
		event = notify.GroupReach(event, m.host, b.names)
	}
	b.sending = true
	g.Unlock()
	accepted := send(event)
	g.Lock()
	b.sending = false
	if !accepted {
		return
	}
	if closing {
		b.release(members)
	} else {
		b.sent = true
	}
}

func (b *reachBatch) release(members map[string]*reachMember) {
	for _, n := range b.names {
		if m := members[n]; m != nil && m.group == b {
			m.group = nil
		}
	}
}

func (b *reachBatch) observeMember(name string, status reach.Status) {
	if status.Closed {
		delete(b.pending, name)
	}
	if status.Open {
		b.pending[name] = true
	}
	if b.first.Since.IsZero() && !status.Since.IsZero() {
		b.first = status
	}
}
