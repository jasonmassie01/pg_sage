package reach

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReachCauses(t *testing.T) {
	for code, want := range map[string]Cause{
		"28P01": Password, "28000": Permission, "57P01": Starting, "57P02": Starting,
		"57P03": Starting, "3D000": Missing, "53300": Full, "XYZ": Unknown,
	} {
		err := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code})
		if got := Classify(err); got != want {
			t.Errorf("%s got %s want %s", code, got, want)
		}
	}
	for _, tc := range []struct {
		e    error
		want Cause
	}{
		{nil, ""}, {&net.OpError{Err: &net.DNSError{}}, Address},
		{&net.OpError{Err: context.DeadlineExceeded}, Timeout},
		{&net.OpError{Err: errors.New("reset")}, Refused},
		{&tls.CertificateVerificationError{Err: errors.New("bad")}, Certificate},
		{errors.New("secret"), Unknown},
	} {
		if got := Classify(tc.e); got != tc.want {
			t.Errorf("got %s want %s", got, tc.want)
		}
	}
	if Password.Sentence("shop") == Refused.Sentence("shop") {
		t.Fatal("blames app for login")
	}
}

func TestOutageDebounceAndRecovery(t *testing.T) {
	var p Probe
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mark := func(sec int, c Cause) Status {
		now := at.Add(time.Duration(sec) * time.Second)
		return p.Observe(now, now, c)
	}
	if s := mark(0, Timeout); s.Down {
		t.Fatal(s)
	}
	if s := mark(5, Timeout); !s.Down || s.Open || !s.Since.Equal(at) {
		t.Fatal(s)
	}
	if s := mark(10, ""); s.Down || s.Open || !s.Since.IsZero() {
		t.Fatal(s)
	}
	mark(30, Refused)
	if s := mark(49, Refused); s.Open {
		t.Fatal(s)
	}
	if s := mark(50, Password); !s.Open || s.Cause != Password {
		t.Fatal(s)
	}
	if s := mark(55, ""); s.Down || !s.Open || s.Recovered.IsZero() {
		t.Fatal(s)
	}
	mark(60, Refused)
	mark(65, "")
	if s := mark(124, ""); !s.Open {
		t.Fatal("premature close", s)
	}
	if s := mark(125, ""); s.Open || s.Down || !s.Closed {
		t.Fatal(s)
	}
	if s := mark(140, ""); s.Closed || s.Failures != 6 {
		t.Fatal(s)
	}
}

func TestConcurrentStatusIsBoundToThePool(t *testing.T) {
	p := &pgxpool.Pool{}
	watch := new(Probe)
	remove := Bind(p, watch)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			now := time.Now()
			for j := 0; j < 10; j++ {
				watch.Observe(now, now, Unknown)
				_ = Snapshot(p)
			}
		}()
	}
	wg.Wait()
	if Snapshot(p).Failures != 80 || Snapshot(new(pgxpool.Pool)).Down {
		t.Fatal("mixed identities")
	}
	remove()
	if Snapshot(p).Failures != 0 {
		t.Fatal("stale probe published")
	}
}

func TestSecondAttemptAvoidsTransientOutage(t *testing.T) {
	n := 0
	fake := func(ctx context.Context, fresh bool) error {
		n++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded")
		}
		if fresh {
			return nil
		}
		return context.DeadlineExceeded
	}
	if got := attempt(context.Background(), fake); got != "" || n != 2 {
		t.Fatal(got, n)
	}
}

func TestOutageAfterClosedStartsFreshDebounce(t *testing.T) {
	var p Probe
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mark := func(sec int, cause Cause) Status {
		now := at.Add(time.Duration(sec) * time.Second)
		return p.Observe(now, now, cause)
	}
	mark(0, Timeout)
	mark(20, Timeout)
	mark(25, "")
	if s := mark(85, ""); !s.Closed || !s.Since.Equal(at) {
		t.Fatalf("closing observation lost the original outage: %+v", s)
	}
	first := mark(90, Refused)
	if first.Closed || first.Down || first.Open || !first.Since.Equal(at.Add(90*time.Second)) {
		t.Fatalf("new episode reused the closed outage: %+v", first)
	}
	if s := mark(95, Refused); s.Open || !s.Down || s.Failures != 4 {
		t.Fatalf("premature interruption: %+v", s)
	}
	if s := mark(110, Refused); !s.Open || s.Failures != 5 || !s.Since.Equal(first.Since) {
		t.Fatalf("second interruption: %+v", s)
	}
}
