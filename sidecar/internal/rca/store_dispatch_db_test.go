package rca

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/notify"
)

type pageFixture struct {
	pool       *pgxpool.Pool
	eng        *Engine
	db         string
	store      *notify.PoolStore
	dispatcher *notify.Dispatcher
	pages      chan string
}

func incidentPages(t *testing.T) *pageFixture {
	t.Helper()
	pool, _ := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	store := notify.NewPoolStore(pool, nil)
	d := notify.NewDefaultDispatcher(store, notify.TargetPolicy{AllowPrivate: true}, nil)
	d.UseOutbox(store)
	eng.WithDispatcher(d)
	return &pageFixture{pool, eng, db, store, d, make(chan string, 8)}
}

func (p *pageFixture) channel(t *testing.T, name string) int {
	t.Helper()
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read Slack payload: %v", err)
		}
		p.pages <- string(b)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(sink.Close)
	ctx := t.Context()
	var id int
	err := p.pool.QueryRow(ctx, `INSERT INTO sage.notification_channels
		(name, type, config, enabled)
		VALUES ($1, 'slack', jsonb_build_object('webhook_url', $2::text), true) RETURNING id`,
		name, sink.URL).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []string{
			"DELETE FROM sage.notification_log WHERE channel_id = $1",
			"DELETE FROM sage.notification_outbox WHERE channel_id = $1",
			"DELETE FROM sage.notification_channels WHERE id = $1",
		} {
			if _, err := p.pool.Exec(bg, q, id); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := p.pool.Exec(ctx, `INSERT INTO sage.notification_rules
		(channel_id, event, min_severity, enabled)
		VALUES ($1, 'incident_detected', 'info', true)`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (p *pageFixture) queued(t *testing.T, id int) int {
	t.Helper()
	var n int
	err := p.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.notification_outbox
		WHERE channel_id=$1 AND event='incident_detected'`, id).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (p *pageFixture) ticker(active bool) *LockChainTicker {
	return NewLockChainTicker(p.eng, p.pool, func(context.Context) ([]analyzer.Finding, error) {
		if active {
			return []analyzer.Finding{chainFinding(4242, 3, 2, "idle in transaction")}, nil
		}
		return nil, nil
	}, time.Minute, noopTestLog)
}

func (p *pageFixture) enableNarration(endpoint string) {
	p.eng.cfg.NarrationEnabled = true
	p.eng.WithLLM(narrEngine(endpoint, true).llmClient)
}

func (p *pageFixture) awaitNarration(t *testing.T) {
	t.Helper()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		var valid bool
		err := p.pool.QueryRow(t.Context(), `SELECT COALESCE(narration->>'source'='llm'
			AND narration->>'text' LIKE '%4242%' AND narration->'citations'->>0='E2', false)
			FROM sage.incidents WHERE database_name=$1`, p.db).Scan(&valid)
		if err != nil {
			t.Fatal(err)
		}
		if valid {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("grounded narration unavailable")
}

func TestFirstPagePrecedesNarrationAndOutlivesFastTick(t *testing.T) {
	p := incidentPages(t)
	ch := p.channel(t, "page_before_model")
	release := make(chan struct{})
	s := newNarrServer(t, func(_ int, w http.ResponseWriter) {
		<-release
		writeCompletion(w, groundedFinal, nil)
	})
	p.enableNarration(s.srv.URL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tick := p.ticker(true)
	done := make(chan error, 1)
	go func() { done <- tick.Tick(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-done
		t.Fatal("first page waited on the model")
	}
	if n := p.queued(t, ch); n != 1 {
		t.Errorf("%d outbox entries before model, want one", n)
	}
	p.drain(t)
	close(release)
	p.awaitNarration(t)
	if err := tick.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p.awaitNarration(t)
	if n := p.queued(t, ch); n != 1 || s.calls.Load() != 1 {
		t.Fatalf("duplicate delivery or narration: rows %d calls %d", n, s.calls.Load())
	}
}

func (p *pageFixture) drain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := p.dispatcher.DrainOutbox(ctx)
	if err != nil || got.Sent != 1 || len(p.pages) != 1 {
		t.Errorf("drain = %+v, %v, pages %d", got, err, len(p.pages))
		return
	}
	msg := <-p.pages
	if !strings.Contains(msg, "Summary (deterministic)") || strings.Contains(msg, "end it or wait") {
		t.Errorf("unexpected Slack message: %q", msg)
	}
}

func TestFirstPageHangingModelCancelledByRunContext(t *testing.T) {
	p := incidentPages(t)
	p.channel(t, "page_hanging")
	started, stopped := make(chan struct{}, 1), make(chan struct{}, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
		stopped <- struct{}{}
	}))
	t.Cleanup(s.Close)
	p.enableNarration(s.URL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tick := p.ticker(true)
	go func() {
		if err := tick.Tick(ctx); err != nil {
			t.Errorf("first tick: %v", err)
		}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("narration not started")
	}
	p.drain(t)
	second := make(chan error, 1)
	go func() { second <- tick.Tick(ctx) }()
	select {
	case err := <-second:
		if err != nil || len(stopped) != 0 {
			t.Errorf("second tick: %v, premature cancellations %d", err, len(stopped))
		}
	case <-time.After(2 * time.Second):
		t.Error("hanging model blocked the second tick")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Error("model request outlived shutdown")
	}
}

type partialOutbox struct {
	*notify.PoolStore
	refuse int
	failed atomic.Bool
}

func (o *partialOutbox) Schedule(ctx context.Context, key notify.StateKey,
	plan func(*notify.NotifyState) notify.ScheduleStep) (bool, error) {
	if key.ChannelID == o.refuse && !o.failed.Swap(true) {
		return false, errors.New("fixture refuses second channel")
	}
	return o.PoolStore.Schedule(ctx, key, plan)
}

func TestFirstPageRetryOnlyMissingChannels(t *testing.T) {
	p := incidentPages(t)
	a, b := p.channel(t, "first"), p.channel(t, "second")
	store := &partialOutbox{PoolStore: p.store, refuse: b}
	p.dispatcher.UseOutbox(store)
	if err := p.ticker(true).Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !store.failed.Load() || p.queued(t, a) != 1 || p.queued(t, b) != 0 {
		t.Fatal("expected just the first channel before retry")
	}
	for range 2 {
		if err := p.ticker(false).Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n, m := p.queued(t, a), p.queued(t, b); n != 1 || m != 1 {
		t.Fatalf("outbox rows after quiet ticks: %d and %d, want one each", n, m)
	}
}

func TestFirstPageRetriesAfterLockedRulesOnEmptyLogTick(t *testing.T) {
	p := incidentPages(t)
	id := p.channel(t, "locked")
	ctx := t.Context()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const lock = "LOCK TABLE sage.notification_rules IN ACCESS EXCLUSIVE MODE"
	if _, err := tx.Exec(ctx, lock); err != nil {
		t.Fatal(err)
	}
	if err := p.ticker(true).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if n := p.queued(t, id); n != 0 {
		t.Fatalf("unexpected page while rules locked: %d", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	lt := NewLogSignalTicker(p.eng, p.pool, &fakeCriticalSource{}, time.Second, noopTestLog)
	for range 2 {
		if err := lt.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := p.queued(t, id); n != 1 {
		t.Fatalf("quiet retry produced %d pages", n)
	}
	p.drain(t)
}

type classUnavailable struct{ *notify.PoolStore }

func (s classUnavailable) ClassRules(context.Context, notify.Class) ([]notify.Rule, error) {
	return nil, fmt.Errorf("class rules unavailable")
}

func TestFirstPageClassReadMustNotSilentlyDrop(t *testing.T) {
	p := incidentPages(t)
	id := p.channel(t, "class_read")
	d := notify.NewDefaultDispatcher(classUnavailable{p.store}, notify.TargetPolicy{}, nil)
	d.UseOutbox(p.store)
	p.eng.WithDispatcher(d)
	if err := p.ticker(true).Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.queued(t, id) != 0 {
		t.Error("partial routes fired before all class rules could be read")
	}
	p.eng.WithDispatcher(p.dispatcher)
	if err := p.ticker(false).Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.queued(t, id) != 1 {
		t.Error("first delivery was lost after routes recovered")
	}
	var empty bool
	err := p.pool.QueryRow(t.Context(), `SELECT narration IS NULL
		FROM sage.incidents WHERE database_name=$1`, p.db).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("no model should leave narration NULL: %v, %v", empty, err)
	}
}
