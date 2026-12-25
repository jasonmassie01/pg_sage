package action

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/sre"
)

type requester struct {
	actor     string
	transport string
	principal string
}

type requesterKey struct{}

// WithRequester binds canonical transport attribution. Only the policy gate's
// trusted principal can supply a principal ID. The display actor is never parsed.
func WithRequester(ctx context.Context, actor, transport string) context.Context {
	return context.WithValue(ctx, requesterKey{}, requester{actor: actor, transport: transport})
}

func requestOwner(ctx context.Context, actor string) (requester, error) {
	r, bound := ctx.Value(requesterKey{}).(requester)
	if !bound {
		r = requester{actor: actor, transport: "http"}
		if actor == systemActor {
			r.transport = "system"
		}
	}
	if ref, ok := policy.PrincipalRefFromContext(ctx); ok {
		if strings.TrimSpace(ref.ID) == "" {
			return requester{}, fmt.Errorf("%w: unbound agent requester", sre.ErrInvalidRequest)
		}
		r.principal = ref.ID
	}
	if strings.TrimSpace(r.actor) == "" || len(r.actor) > 200 {
		return requester{}, fmt.Errorf("%w: missing or invalid approval actor",
			sre.ErrInvalidRequest)
	}
	if r.transport != "mcp" && r.transport != "http" && r.transport != "system" {
		return requester{}, fmt.Errorf("%w: invalid requester transport", sre.ErrInvalidRequest)
	}
	return r, nil
}

// record binds a read receipt only to the exact existing proposal. Retrying
// with a different target or investigation must never confer another receipt.
func (r requester) record(ctx context.Context, tx pgx.Tx, id int, item ApprovalItem) error {
	var matches bool
	err := tx.QueryRow(ctx, `/* pg_sage */ WITH matched AS (
 SELECT q.id FROM sage.action_queue q JOIN sage.findings f ON f.id=q.finding_id
 WHERE q.id=$1 AND q.proposed_sql=$8 AND q.action_type='cancel_backend'
 AND f.detail->>'database'=$5 AND f.detail->>'investigation_id'=$6::uuid::text
 AND f.detail->>'proposal_id'=$7::uuid::text
 AND f.detail->'signal_target'->>'backend_start'=$9
 ), receipt AS (
 INSERT INTO sage.queue_requester
 (queue_id,actor,principal_id,transport,database_name,investigation_id,proposal_id)
 SELECT id,$2,$3,$4,$5,$6::uuid,$7::uuid FROM matched
 ON CONFLICT (queue_id,actor,principal_id,transport) DO NOTHING
 ) SELECT EXISTS(SELECT 1 FROM matched)`,
		id, r.actor, r.principal, r.transport, item.Database, string(item.InvestigationID),
		string(item.ProposalID), item.SQL, item.BackendStart.UTC().Format(time.RFC3339Nano),
	).Scan(&matches)
	if err != nil {
		return err
	}
	if !matches {
		return fmt.Errorf("%w: approval target mismatch", sre.ErrInvalidRequest)
	}
	return nil
}
