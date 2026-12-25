package rca

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Model summaries are best effort. Never build up model work behind a slow
// request. One engine owns at most one worker, capped in both time and turns.
func (e *Engine) startNarration(run context.Context, pool *pgxpool.Pool, sent []pendingEvent) {
	if len(sent) == 0 || run.Err() != nil {
		return
	}
	e.mu.Lock()
	enabled := e.cfg.NarrationEnabled && e.llmClient != nil && e.llmClient.IsEnabled()
	e.mu.Unlock()
	if !enabled || !e.narrating.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer e.narrating.Store(false)
		ns := e.narrationBatch(run, sent)
		for i, n := range ns {
			if n.Source != NarrationLLM || run.Err() != nil {
				continue
			}
			e.storeNarration(run, pool, sent[i].incident.ID, n)
		}
	}()
}

func (e *Engine) narrationBatch(run context.Context, batch []pendingEvent) []Narration {
	ctx, cancel := context.WithTimeout(run, narrationBatchTimeout)
	defer cancel()
	out := make([]Narration, len(batch))
	attempts := 0
	for i, p := range batch {
		if ctx.Err() != nil {
			break
		}
		if !narratedEvent(p.event.Type) {
			continue
		}
		if attempts >= narrationBatchLimit {
			out[i] = DeterministicNarration(p.incident).fallback("cycle narration limit reached")
			continue
		}
		out[i] = e.narrate(ctx, p.incident)
		if out[i].llmAttempted {
			attempts++
		}
	}
	return out
}

func (e *Engine) storeNarration(ctx context.Context, pool *pgxpool.Pool, id string, n Narration) {
	write, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := pool.Exec(write, `/* pg_sage */
		UPDATE sage.incidents SET narration=$2::jsonb WHERE id=$1`, id, n)
	if err != nil && ctx.Err() == nil {
		e.logFn("warn", "rca: store narration for incident %s: %v", id, err)
	}
}
