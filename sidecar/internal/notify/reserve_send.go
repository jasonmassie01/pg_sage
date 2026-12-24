package notify

import (
	"context"
	"sync"
	"time"
)

var retryPageAfter = []time.Duration{
	30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute,
}

func (b *Reserve) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	go b.refreshRoutes(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-b.wake:
		}
		b.Flush(ctx, time.Now().UTC())
	}
}

func (b *Reserve) refreshRoutes(ctx context.Context) {
	var next time.Time
	var epoch uint64
	for ctx.Err() == nil {
		if time.Now().After(next) || epoch != routeEpoch.Load() {
			epoch = routeEpoch.Load()
			step, done := context.WithTimeout(ctx, 20*time.Second)
			err := b.Refresh(step)
			done()
			next = time.Now().Add(10 * time.Minute)
			if err != nil {
				b.dispatch.logFn("WARN", "Could not refresh the emergency routes. Retrying in 30 seconds.")
				next = time.Now().Add(30 * time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (b *Reserve) Flush(ctx context.Context, now time.Time) {
	b.flush.Lock()
	defer b.flush.Unlock()
	b.mu.Lock()
	if b.epoch != routeEpoch.Load() || (b.routes.Leader != nil && !*b.routes.Leader) {
		b.mu.Unlock()
		return
	}
	var wg sync.WaitGroup
	for k, p := range b.state.Messages {
		if p.sending || p.At.After(now) || p.Opened && !p.Event.Resolve {
			continue
		}
		ch, ok := b.destination(p)
		if !ok {
			delete(b.state.Messages, k)
			b.durable()
			continue
		}
		e, allowed := channelEvent(ch, p.Event)
		if !allowed {
			continue
		}
		p.sending = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.try(ctx, now, k, ch, e)
		}()
	}
	b.mu.Unlock()
	wg.Wait()
	b.replay(ctx)
}

func (b *Reserve) try(ctx context.Context, now time.Time, k string, ch Channel, e Event) {
	step, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	d := b.dispatch
	e = d.forDelivery(ch, e)
	sender := d.senders[ch.Type]
	if sender == nil {
		b.mu.Lock()
		delete(b.state.Messages, k)
		b.durable()
		b.mu.Unlock()
		return
	}
	messageID, err := send(step, sender, ch, e)
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.durable()
	p := b.state.Messages[k]
	p.sending = false
	if err != nil {
		if !e.Resolve && p.Event.Resolve {
			delete(b.state.Messages, k)
			return
		}
		p.At = now.Add(retryPageAfter[min(p.Attempts, len(retryPageAfter)-1)])
		p.Attempts++
		return
	}
	at := time.Now().UTC()
	b.state.Journal = append(b.state.Journal, Delivery{ChannelID: ch.ID, Event: e,
		Status: "sent", ProviderMessageID: messageID, SentAt: &at})
	if e.Resolve {
		delete(b.state.Messages, k)
	} else {
		p.Opened = true
	}
}

func (b *Reserve) replay(ctx context.Context) {
	recorder, ok := b.dispatch.store.(DeliveryRecorder)
	if !ok {
		return
	}
	step, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	for step.Err() == nil {
		b.mu.Lock()
		if len(b.state.Journal) == 0 {
			b.mu.Unlock()
			return
		}
		rec := b.state.Journal[0]
		b.mu.Unlock()
		if err := recorder.RecordDelivery(step, rec); err != nil {
			return
		}
		b.mu.Lock()
		b.state.Journal = b.state.Journal[1:]
		b.durable()
		b.mu.Unlock()
	}
}
