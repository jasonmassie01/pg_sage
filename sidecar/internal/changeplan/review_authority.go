package changeplan

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/mcptoken"
)

// ReviewAuthority identifies the API's user and token store. A missing
// control database cannot establish authority for a delayed review pilot.
type ReviewAuthority struct {
	Control        *pgxpool.Pool
	DatabaseGrants bool
}

type reviewPrincipalKey struct{}
type reviewCredential struct {
	Kind      string `json:"kind"`
	Owner     int    `json:"owner"`
	TokenID   string `json:"token_id,omitempty"`
	CreatedUS int64  `json:"created_us,omitempty"`
}

// WithReviewToken records only the public ID of the operator credential.
// Both a session and a bearer request can select the "api" channel.
func WithReviewToken(ctx context.Context, id string, owner int) context.Context {
	return context.WithValue(ctx, reviewPrincipalKey{}, reviewCredential{
		Kind: "operator_token", Owner: owner, TokenID: id})
}

// WithReviewUser binds a session or mapped chat user to the original
// account. User IDs can recur when a fleet changes its control database.
// PostgreSQL timestamps round-trip through UnixMicro without a float cast.
func WithReviewUser(ctx context.Context, id int, created time.Time) context.Context {
	c := reviewCredential{Kind: "user", Owner: id}
	if !created.IsZero() {
		c.CreatedUS = created.UnixMicro()
	}
	return context.WithValue(ctx, reviewPrincipalKey{}, c)
}

func (c reviewCredential) valid(user int, via Via) bool {
	if c.Owner != user || user <= 0 {
		return false
	}
	switch c.Kind {
	case "user":
		return c.TokenID == "" && c.CreatedUS > 0 &&
			(via == ViaAPI || via == ViaUI || via == ViaChat)
	case "operator_token":
		return c.TokenID != "" && c.CreatedUS == 0 && (via == ViaAPI || via == ViaCLI)
	}
	return false
}

// Approval events are chained and committed atomically with the decision.
// A repeat of an existing approval never replaces its original credential.
func recordReviewAuthority(ctx context.Context, tx pgx.Tx, p Plan, user int, via Via,
	detail map[string]any) error {
	if !p.reviewPilot() {
		return nil
	}
	credential, ok := ctx.Value(reviewPrincipalKey{}).(reviewCredential)
	if !ok {
		// Local, in-process decisions use the account in this store.
		// Remote authenticated requests always provide their own identity.
		if tx == nil || (via != ViaUI && via != ViaAPI) {
			return ErrNotApprovable
		}
		var created time.Time
		err := tx.QueryRow(ctx, `/* pg_sage */ SELECT created_at FROM sage.users
 WHERE id=$1 AND disabled_at IS NULL`, user).Scan(&created)
		if err != nil || created.IsZero() {
			return ErrNotApprovable
		}
		credential = reviewCredential{Kind: "user", Owner: user, CreatedUS: created.UnixMicro()}
	}
	if !credential.valid(user, via) {
		return ErrNotApprovable
	}
	detail["review_authority"] = credential
	return nil
}

var errReviewAuthority = errors.New("current review approver authority could not be established")

// errReviewUnavailable marks a failed read of the review's authority or
// evidence (a control or history store outage, a timeout). It is not a
// refusal: the approved plan waits and the next tick checks again.
var errReviewUnavailable = errors.New("review authority or evidence could not be read")

// refuseReview is a definite refusal that names why.
func refuseReview(why string) error { return fmt.Errorf("%w: %s", errReviewAuthority, why) }

// reviewReadFailed keeps the cause of a failed read, retryable.
func reviewReadFailed(what string, err error) error {
	return fmt.Errorf("%w: %s: %w", errReviewUnavailable, what, err)
}

func (e *Engine) admitApprover(ctx context.Context, tx pgx.Tx, p Plan, s Step) (int, error) {
	if p.reviewPilot() {
		return e.reviewApprover(ctx, tx, p)
	}
	return startApprover(ctx, tx, p, s)
}

// Before queue insertion there is no decided actor. Thereafter the actor
// must agree with the live approval and the immutable queue decision.
func (e *Engine) checkReviewApprover(ctx context.Context, tx pgx.Tx, p Plan, approver int) error {
	who, err := e.reviewApprover(ctx, tx, p)
	if err != nil {
		return err
	}
	if approver != 0 && who != approver {
		return ErrNotApproved
	}
	return nil
}

// Resolve the exact, non-voided plan approval and, when present, the
// step-specific decision. A valid step cannot preserve a revoked plan.
func (e *Engine) reviewApprover(ctx context.Context, tx pgx.Tx, p Plan) (int, error) {
	if len(p.Steps) != 1 || !p.reviewPilot() || e.cfg.Database == "" {
		return 0, ErrNotApproved
	}
	a, err := liveApproval(ctx, tx, p.ID)
	if err != nil {
		return 0, err
	}
	if a == nil || a.PlanHash != p.PlanHash {
		return 0, ErrNotApproved
	}
	who := a.ApproverUserID
	if err = e.checkReviewActor(ctx, tx, p, nil, a.ID, who, a.Via); err != nil {
		return 0, err
	}
	step, err := liveStepApproval(ctx, tx, p.Steps[0].ID)
	if err != nil {
		return 0, err
	}
	if step != nil {
		if step.PlanID != p.ID || step.PlanHash != p.PlanHash {
			return 0, ErrNotApproved
		}
		who = step.ApproverUserID
		if err = e.checkReviewActor(ctx, tx, p, &step.StepID, step.ID, who, step.Via); err != nil {
			return 0, err
		}
	}
	return who, nil
}

func (e *Engine) checkReviewActor(ctx context.Context, tx pgx.Tx, p Plan,
	stepID *int64, approval int64, user int, via Via) error {
	field := "approval_id"
	if stepID != nil {
		field = "step_approval_id"
	}
	rows, err := tx.Query(ctx, `/* pg_sage */ SELECT detail->'review_authority'
 FROM sage.plan_event WHERE plan_id=$1 AND plan_hash=$2 AND actor=$3 AND kind=$4
 AND step_id IS NOT DISTINCT FROM $5::bigint AND detail->>($6::text)=$7
 AND detail->>'via'=$8`, p.ID, p.PlanHash, userActor(user), string(EventApproved),
		stepID, field, strconv.FormatInt(approval, 10), string(via))
	if err != nil {
		return reviewReadFailed("read the approval credential", err)
	}
	credential, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[reviewCredential])
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, pgx.ErrTooManyRows) {
		return refuseReview("the approval has no single recorded credential")
	}
	if err != nil {
		return reviewReadFailed("read the approval credential", err)
	}
	if !credential.valid(user, via) {
		return refuseReview("the recorded credential does not match the approval")
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	a := e.cfg.ReviewAuthority
	if a.Control == e.cfg.Pool {
		// Reuse the local read-committed transaction. The effect already
		// holds its target lease, and smaller pools may have no spare session.
		return a.check(lookup, tx, credential, e.cfg.Database)
	}
	return a.check(lookup, a.Control, credential, e.cfg.Database)
}

// Read role, enabled status, grants and the exact bearer (when used) from
// one PostgreSQL statement snapshot. Only fixed clauses vary by credential
// and enforcement mode. Never fetch the bearer secret, hash or session ID.
func (a ReviewAuthority) check(ctx context.Context, q querier,
	c reviewCredential, database string) error {
	if a.Control == nil || q == nil || database == "" || c.Owner <= 0 {
		return refuseReview("no control database or approver to check")
	}
	grantSQL := "'{}'::jsonb"
	if a.DatabaseGrants {
		grantSQL = `COALESCE((SELECT jsonb_object_agg(g.database_name,g.role)
      FROM sage.user_database_grants g WHERE g.user_id=u.id),'{}'::jsonb)`
	}
	query := `/* pg_sage */ SELECT u.role, ` + grantSQL + `
 FROM sage.users u WHERE u.id=$1 AND u.disabled_at IS NULL`
	args := []any{c.Owner}
	switch {
	case c.Kind == "user" && c.TokenID == "" && c.CreatedUS > 0:
		// The account must still exist, independent of browser lifetime.
		query += " AND u.created_at=$2::timestamptz"
		args = append(args, time.UnixMicro(c.CreatedUS))
	case c.Kind == "operator_token" && c.TokenID != "":
		query += ` AND EXISTS(SELECT FROM sage.mcp_tokens t
      WHERE t.owner_user_id=u.id AND t.id=$2::uuid AND t.kind=$3
      AND t.revoked_at IS NULL AND t.expires_at>clock_timestamp()
      AND $4=ANY(t.scopes) AND (t.databases=ARRAY['*']::text[] OR $5=ANY(t.databases)))`
		args = append(args, c.TokenID, string(mcptoken.KindOperator), mcptoken.ScopeApprove, database)
	default:
		return refuseReview("unsupported approval credential")
	}
	var role string
	var grants map[string]string
	err := q.QueryRow(ctx, query, args...).Scan(&role, &grants)
	if errors.Is(err, pgx.ErrNoRows) {
		return refuseReview("the approver is disabled or removed, " +
			"or the token is revoked or expired")
	}
	if err != nil {
		return reviewReadFailed("read the approver's account", err)
	}
	if grants == nil ||
		!auth.RoleAtLeast(auth.EffectiveDatabaseRole(role, grants, database), auth.RoleOperator) {
		return refuseReview("the approver no longer holds the operator role on " + database)
	}
	return nil
}
