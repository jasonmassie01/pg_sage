// Package copies remembers replica observations in the monitored database.
// A read error never advances the book. The caller must treat it as unknown.
package copies

import (
	"github.com/pg-sage/sidecar/internal/provider"
	"strings"
	"time"
	"unicode"
)

type Key struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Addr string `json:"addr"`
}

func (k Key) Valid() bool {
	switch k.Kind {
	case "standby", "reader", "logical":
	default:
		return false
	}
	return len(k.Name) > 0 && len(k.Name) <= 128 && len(k.Addr) > 0 && len(k.Addr) <= 64 &&
		strings.IndexFunc(k.Name+k.Addr, unicode.IsControl) < 0
}

type Reading struct {
	Key
	LagSeconds float64
}

type Seen struct {
	Reading
	First, Last                   time.Time
	Known, Gone, Lagging, Retired bool
	Returned                      *time.Time
}

type Status struct {
	Rows    map[Key]Seen
	Unknown bool
	At      time.Time
}

func advance(book map[Key]Seen, live []Reading, at time.Time) {
	for _, v := range live {
		x, exists := book[v.Key]
		if !exists || x.Retired || (!x.Known && at.Sub(x.Last) > 5*time.Minute) {
			x = Seen{Reading: Reading{Key: v.Key, LagSeconds: -1}, First: at}
		}
		x.Known = x.Known || at.Sub(x.First) >= 10*time.Minute
		if x.Gone {
			if x.Returned == nil {
				x.Returned = &at
			}
			if at.Sub(*x.Returned) >= 5*time.Minute {
				x.Gone = false
				x.Returned = nil
			}
		}
		if !x.Gone && v.LagSeconds >= 0 {
			x.Lagging = v.LagSeconds >= 300 && (x.Lagging || x.LagSeconds >= 300)
		}
		x.Reading, x.Last = v, at
		book[v.Key] = x
	}
	for k, x := range book {
		if x.Last.Equal(at) || x.Retired {
			continue
		}
		x.Returned = nil
		gap := at.Sub(x.Last)
		if x.Known && gap >= 5*time.Minute && gap <= 7*24*time.Hour {
			x.Gone = true
		}
		book[k] = x
	}
}

func assess(book map[Key]Seen, first, at time.Time, platform string, days int) Status {
	window := time.Duration(max(35, days)) * 24 * time.Hour
	unknown := first.IsZero() || at.Sub(first) < window
	switch provider.Canonical(platform) {
	case "", provider.Neon, provider.Lakebase, provider.AlloyDB, provider.Unknown:
		unknown = true
	}
	for k, x := range book {
		if k.Kind != "logical" && at.Sub(x.Last) < window {
			unknown = true
		}
	}
	return Status{Rows: book, Unknown: unknown, At: at}
}

func moves(book map[Key]Seen, live []Reading, at time.Time) map[Key]Key {
	changed := map[Key]Key{}
	for _, v := range live {
		if _, seen := book[v.Key]; seen || v.Name == "(no name)" {
			continue
		}
		var match Key
		var count int
		for k, x := range book {
			if !x.Retired && k.Kind == v.Kind && k.Name == v.Name && at.Sub(x.Last) <= 10*time.Minute {
				match = k
				count++
			}
		}
		for _, r := range live {
			if r.Kind == v.Kind && r.Name == v.Name {
				count++
			}
		}
		if count == 2 && match.Name != "" {
			changed[match] = v.Key
		}
	}
	return changed
}
