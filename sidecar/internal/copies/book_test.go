package copies

import (
	"testing"
	"time"
)

func TestCopyContinuity(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	key := Key{"standby", "east", "127.0.0.1"}
	one := []Reading{{Key: key, LagSeconds: 601}}
	prev := map[Key]Seen{}
	for i := 0; i <= 10; i++ {
		advance(prev, one, start.Add(time.Duration(i)*time.Minute))
		x := prev[key]
		if x.Lagging != (i > 0) || x.Known != (i == 10) {
			t.Fatalf("minute %d: %+v", i, x)
		}
	}
	advance(prev, nil, start.Add(14*time.Minute))
	if prev[key].Gone {
		t.Fatal("too early")
	}
	advance(prev, nil, start.Add(15*time.Minute))
	if x := prev[key]; !x.Gone || !x.Lagging {
		t.Fatalf("gone must hold lag: %+v", x)
	}
	one[0].LagSeconds = 0
	for i := 16; i <= 21; i++ {
		advance(prev, one, start.Add(time.Duration(i)*time.Minute))
		if x := prev[key]; x.Gone != (i < 21) || x.Lagging != (i < 21) {
			t.Fatalf("recovery %d: %+v", i, x)
		}
	}
	x := prev[key]
	x.Retired = true
	prev[key] = x
	if !assess(prev, start, start.Add(34*24*time.Hour), "postgres", 35).Unknown ||
		assess(prev, start, start.Add(36*24*time.Hour), "postgres", 35).Unknown {
		t.Fatal("retirement does not erase recent read history")
	}
}

func TestUnknownIsNotProofOfNoOtherReaders(t *testing.T) {
	start := time.Unix(1700000000, 0)
	now := start.Add(36 * 24 * time.Hour)
	if !assess(nil, now, now, "postgres", 35).Unknown {
		t.Fatal("brand new server")
	}
	for _, p := range []string{"neon", "lakebase", "alloydb", "unknown"} {
		if !assess(nil, start, now, p, 35).Unknown {
			t.Errorf("invisible platform %s", p)
		}
	}
	x := Key{"logical", "feed", "local"}
	if assess(map[Key]Seen{x: {Last: now}}, start, now, "postgres", 35).Unknown {
		t.Fatal("logical subscriber cannot scan publisher indexes")
	}
	prev := map[Key]Seen{}
	advance(prev, []Reading{{Key: x}}, now)
	advance(prev, nil, now.Add(15*time.Minute))
	if prev[x].Gone {
		t.Fatal("short initial transfer")
	}
}

func TestReconnectMovesOnlyOneUnambiguousAddress(t *testing.T) {
	start := time.Unix(1700000000, 0)
	old := Key{"standby", "west", "10.0.0.1"}
	next := Key{"standby", "west", "10.0.0.2"}
	prev := map[Key]Seen{old: {Reading: Reading{Key: old}, Known: true, Last: start}}
	if got := moves(prev, []Reading{{Key: next}}, start.Add(9*time.Minute)); got[old] != next {
		t.Fatalf("did not follow restart: %v", got)
	}
	if got := moves(prev, []Reading{{Key: old}, {Key: next}}, start); len(got) > 0 {
		t.Fatalf("merged: %v", got)
	}
	if got := moves(prev, []Reading{{Key: next}}, start.Add(11*time.Minute)); len(got) > 0 {
		t.Fatalf("followed unrelated connection: %v", got)
	}
}
