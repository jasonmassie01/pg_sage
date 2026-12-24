package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

const historyProfile = "review_telemetry_v1"

// Model samples run concurrently. Each read waits within the episode deadline,
// then rechecks the lease. The model budget was reserved across all samples.
var reviewReadSlots = make(chan struct{}, 2)

func (e *episode) acquireRead(ctx context.Context) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case reviewReadSlots <- struct{}{}:
	}
	release := func() { <-reviewReadSlots }
	if err := e.checkOwner(ctx); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// A cancelled caller can no longer write a receipt with its query context.
// Only the receipt gets a cleanup deadline. The stage still requires the
// current owner and revision, so an operator cancellation fences this write.
func (e *episode) recordReadFailure(ctx context.Context, start time.Time, name, why string,
	cause error, details any) error {
	if ctx.Err() != nil {
		cause = ctx.Err()
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	if err := e.stage(cleanup, start, name, "failed", why, failureOutput(cause, details)); err != nil {
		return err
	}
	return ctx.Err()
}

type historyQuery struct {
	canonical, fingerprint, view string
	fields, predicate, sort      string
	hours, limit                 int
	args                         []any
	aggregate                    bool
}

func decodeHistory(raw json.RawMessage) (historyQuery, error) {
	invalid := agentloop.ErrInvalidArgs
	if len(raw) > 2048 || !json.Valid(raw) {
		return historyQuery{}, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if delim, err := d.Token(); err != nil || delim != json.Delim('{') {
		return historyQuery{}, invalid
	}
	var hours int
	var sql string
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return historyQuery{}, invalid
		}
		seen[key] = true
		switch key {
		case "hours":
			if d.Decode(&hours) != nil {
				return historyQuery{}, invalid
			}
		case "sql":
			if d.Decode(&sql) != nil || sql == "" {
				return historyQuery{}, invalid
			}
		default:
			return historyQuery{}, invalid
		}
	}
	if hours < 1 || hours > 24 {
		return historyQuery{}, invalid
	}
	if sql == "" {
		return historyQuery{hours: hours, view: "review_hourly"}, nil
	}
	q, err := parseHistorySQL(sql)
	q.hours = hours
	return q, err
}

func (q historyQuery) receipt() map[string]any {
	doc := map[string]any{"profile": historyProfile, "view": q.view, "requested_hours": q.hours,
		"scope": "current database", "coverage": "view hours before filtering, completed UTC hours"}
	if q.view == "review_hourly" {
		doc["source"] = "sage.query_rollup_hourly"
		doc["formula"] = "sum(exec_ms) / sum(calls)"
	} else {
		doc["source"] = "sage.query_rollup_coverage"
	}
	if q.canonical != "" {
		doc["sql"] = q.canonical
		doc["fingerprint"] = q.fingerprint
		doc["row_limit"] = q.limit
	}
	return doc
}

func (e *episode) historyTool() func(context.Context, json.RawMessage) (agentloop.Output, error) {
	var sequence atomic.Int64
	return func(ctx context.Context, raw json.RawMessage) (agentloop.Output, error) {
		start := time.Now()
		q, err := decodeHistory(raw)
		n := sequence.Add(1)
		if err != nil {
			return e.refuseHistory(ctx, start, n, raw, err)
		}
		release, err := e.acquireRead(ctx)
		if err != nil {
			return agentloop.Output{}, agentloop.Abort(err)
		}
		defer release()
		name := fmt.Sprintf("history_%d", n)
		d := e.Config.Review.DeepReview
		if !d.DiscoveryEnabled || e.Profile != historyProfile || d.HistoryProfile != e.Profile {
			return e.refuseHistory(ctx, start, n, raw, agentloop.ErrInvalidArgs)
		}
		doc, err := e.history(ctx, q)
		if err != nil || ctx.Err() != nil {
			why := "history unavailable"
			if s := e.recordReadFailure(ctx, start, name, why, err, q.receipt()); s != nil {
				return agentloop.Output{}, agentloop.Abort(s)
			}
			return agentloop.Output{}, errors.New("review history unavailable")
		}
		if err = e.stage(ctx, start, name, "done", historyProfile, doc); err != nil {
			return agentloop.Output{}, agentloop.Abort(err)
		}
		id := fmt.Sprintf("review/%d/%d/%s", e.RunID, e.Revision, name)
		ev := &agentloop.Evidence{ID: id, Digest: fmt.Sprintf("%x", sha256.Sum256(doc)),
			Label: q.view + " statistics, completed UTC hours", Text: string(doc)}
		return agentloop.Output{Status: "ok", Text: ev.Text, Evidence: ev}, nil
	}
}

// Rejected requests retain a digest, never untrusted SQL or its parse error.
func (e *episode) refuseHistory(ctx context.Context, start time.Time, n int64,
	raw json.RawMessage, err error) (agentloop.Output, error) {
	name := fmt.Sprintf("history_refused_%d", n)
	reason := "outside the review telemetry profile"
	if errors.Is(err, sqlast.ErrUnavailable) {
		reason = "review history SQL parser unavailable"
	}
	log := map[string]string{"request_sha256": fmt.Sprintf("%x", sha256.Sum256(raw))}
	if s := e.stage(ctx, start, name, "skipped", reason, log); s != nil {
		return agentloop.Output{}, agentloop.Abort(s)
	}
	return agentloop.Output{}, fmt.Errorf("%s: %w", reason, err)
}
