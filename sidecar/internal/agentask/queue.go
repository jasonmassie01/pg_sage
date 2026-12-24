package agentask

import (
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"

	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

func (s Submission) owner() string {
	if s.Principal != "" {
		return s.Principal
	}
	return s.Actor
}

func (s Submission) enqueue(ctx context.Context, p Proposal, a Answer) (Answer, error) {
	hash := sha256.Sum256([]byte(s.owner() + "\x00" + s.Database + "\x00" + p.SQL))
	key := fmt.Sprintf("agent_ask:%x", hash[:])
	var id int
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var n int
		var err error
		id, n, err = s.pending(ctx, tx, key)
		if err != nil || id > 0 {
			return err
		}
		if n >= asklimit.Max {
			a = Answer{Verdict: "refuse", Reason: "too_many_requests",
				Text: "10 of your asks still wait for a person.", Fix: "Try again after an answer."}
			return nil
		}
		if p.Finding == 0 {
			p.Finding, err = s.carrier(ctx, tx, p, key)
			if err != nil {
				return err
			}
		} else if err = checkFix(ctx, tx, p); err != nil {
			return err
		}
		id, err = s.insert(ctx, tx, p, key)
		return err
	})
	if err != nil {
		return Answer{}, fmt.Errorf("record the review request: %w", err)
	}
	if id != 0 {
		a.Handle = "change_approval:" + strconv.Itoa(id)
		a.State, a.Title = "waiting", p.Title
	}
	return a, nil
}

func (s Submission) pending(ctx context.Context, tx pgx.Tx, key string) (int, int, error) {
	n, err := asklimit.Count(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	var id int
	err = tx.QueryRow(ctx, `SELECT COALESCE(max(id) FILTER(WHERE identity_key=$2),0)
 FROM sage.action_queue WHERE proposed_via='agent'
 AND COALESCE(NULLIF(principal_id,''),proposed_by)=$1
 AND status IN ('pending','scheduled','approved','executing')
 AND (expires_at IS NULL OR expires_at>now())`, s.owner(), key).Scan(&id)
	return id, n, err
}

func (s Submission) carrier(ctx context.Context, tx pgx.Tx, p Proposal, key string) (int, error) {
	detail, err := json.Marshal(map[string]string{"agent_reason": s.Reason, "agent": s.Name,
		"target": p.Target, "origin": "agent"})
	if err != nil {
		return 0, err
	}
	var id int
	err = tx.QueryRow(ctx, `INSERT INTO sage.findings
 (category,severity,object_type,object_identifier,title,detail,recommended_sql,rollback_sql)
 VALUES('agent_ask','info','table',$1,$2,$3::jsonb,$4,$5)
 ON CONFLICT (category,object_identifier) WHERE status='open'
 DO UPDATE SET last_seen=now(),detail=EXCLUDED.detail,title=EXCLUDED.title
 RETURNING id`, key, p.Title, detail, p.SQL, p.Undo).Scan(&id)
	return id, err
}

func checkFix(ctx context.Context, tx pgx.Tx, p Proposal) error {
	var id int
	err := tx.QueryRow(ctx, `SELECT id FROM sage.findings WHERE id=$1 AND status='open'
 AND category<>'agent_ask' AND recommended_sql=$2 AND COALESCE(rollback_sql,'')=$3
 FOR UPDATE`, p.Finding, p.SQL, p.Undo).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("This issue changed. Read it again.")
	}
	return err
}

func (s Submission) insert(ctx context.Context, tx pgx.Tx, p Proposal, key string) (int, error) {
	var db *int
	if s.DatabaseID != nil {
		n := int(*s.DatabaseID)
		db = &n
	}
	expires := time.Now().Add(30 * 24 * time.Hour)
	meta := store.ActionProposalMetadata{ActionType: p.Kind, IdentityKey: key, ExpiresAt: &expires,
		PolicyDecision: "queue_approval", ProposedVia: "agent", ProposedBy: s.Actor, PrincipalID: s.Principal}
	risk := "safe"
	if p.Kind != "create_index_concurrently" {
		risk = "high"
	}
	id, err := store.ProposeTx(ctx, tx, db, p.Finding, p.SQL, p.Undo, risk, meta)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO sage.queue_requester(queue_id,actor,principal_id,
 transport,database_name,investigation_id,proposal_id)
 VALUES($1,$2,$3,'mcp',$4,gen_random_uuid(),gen_random_uuid())`, id, s.Actor, s.Principal, s.Database)
	return id, err
}
