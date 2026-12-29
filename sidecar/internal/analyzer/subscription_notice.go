package analyzer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Called inside the same transaction as the upsert and counter advance.
// The partial unique index on open findings makes a missing source an error.
func (p *subscriptionChanges) recordOpen(ctx context.Context, tx pgx.Tx,
	findings []Finding, changes []upsertOutcome) error {
	if !p.notify {
		return nil
	}
	var keys []string
	for i, outcome := range changes {
		switch outcome {
		case outcomeOpened, outcomeReopened, outcomeEscalated:
			keys = append(keys, findings[i].ObjectIdentifier)
		case outcomeUpdated:
			// The control outbox suppresses channels that already received
			// this episode. A cancelled opening has no such receipt.
			f := findings[i]
			if f.Category == "subscription_errors" && p.renew[f.ObjectIdentifier] {
				keys = append(keys, f.ObjectIdentifier)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	// An escalation replaces the unscheduled warning for this exact
	// generation. Leave active leases and earlier closures in order.
	tag, err := tx.Exec(ctx, `/* pg_sage analyzer */
	    WITH opening AS (
	        SELECT category, object_identifier, id, created_at, title, severity
	        FROM sage.findings WHERE category=$2 AND object_identifier=ANY($3::text[])
	          AND status='open'
	    ), replaced AS (
	        DELETE FROM sage.subscription_notice n USING opening f
	        WHERE n.database_name=$1 AND n.category=f.category
	          AND n.object_identifier=f.object_identifier AND n.finding_id=f.id
	          AND n.finding_created_at=f.created_at AND NOT n.closing
	          AND n.severity<>f.severity AND n.available_at<=statement_timestamp()
	    )
	    INSERT INTO sage.subscription_notice
	        (database_name, category, object_identifier, finding_id, finding_created_at,
	         title, severity, closing)
	    SELECT $1, category, object_identifier, id, created_at, title, severity, false
	    FROM opening ORDER BY id`, p.database, findings[0].Category, keys)
	if err != nil {
		return fmt.Errorf("record opening of subscription alert: %w", err)
	}
	if tag.RowsAffected() != int64(len(keys)) {
		return errors.New("subscription alert source changed while saving")
	}
	return nil
}

type subscriptionNotice struct {
	id, attempt, findingID int64
	created                time.Time
	f                      Finding
	closing, retired       bool
	accepted, eligible     []int32
	status                 string
}

func (n subscriptionNotice) event(a *Analyzer) notify.Event {
	f := n.f
	var e notify.Event
	if n.closing {
		e = notify.FindingResolvedEvent(f.Title, a.databaseName, f.Category,
			f.ObjectIdentifier, f.Severity)
		e = ClearedFinding{Retired: n.retired, ObjectIdentifier: f.ObjectIdentifier}.closureEvent(e)
	} else {
		e = a.findingEvent(f)
	}
	e.Data["finding_id"] = strconv.FormatInt(n.findingID, 10)
	e.Data["finding_created_at"] = n.created.UTC().Format(time.RFC3339Nano)
	if len(n.eligible) > 0 {
		e.OnlyChannels = make(map[int]bool, len(n.eligible))
		for _, id := range n.eligible {
			e.OnlyChannels[int(id)] = true
		}
	}
	e.SkipChannels = make(map[int]bool, len(n.accepted))
	for _, id := range n.accepted {
		e.SkipChannels[int(id)] = true
	}
	return e
}

type noticeSubmitter interface {
	SubmitWithOutcomes(context.Context, notify.Event) (notify.DispatchResult,
		[]notify.ChannelOutcome, error)
}

func (n *subscriptionNotice) schedule(ctx context.Context, a *Analyzer) error {
	if !n.closing && n.status != "open" {
		// Cancellation takes priority over a late page. A closing notice
		// has its own durable row, even after the finding ages out.
		n.eligible = nil
		return nil
	}
	e := n.event(a)
	d, ok := a.dispatcher.(noticeSubmitter)
	if !ok {
		return a.dispatcher.Dispatch(ctx, e)
	}
	result, outcomes, err := d.SubmitWithOutcomes(ctx, e)
	for _, o := range outcomes {
		switch o.Status {
		case notify.OutcomeSent, notify.OutcomeQueued, notify.OutcomeHeld, notify.OutcomeMuted:
			if !slices.Contains(n.accepted, int32(o.ChannelID)) {
				n.accepted = append(n.accepted, int32(o.ChannelID))
			}
		}
	}
	if err != nil {
		return err
	}
	if result.Refused+result.Failed > 0 {
		return fmt.Errorf("subscription alert refused on %d routes, failed on %d",
			result.Refused, result.Failed)
	}
	return nil
}
