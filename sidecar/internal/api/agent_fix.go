package api

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/agentask"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

// ResolveAgentFix accepts one live finding. No caller may supply its SQL,
// risk, execution mode or inverse. The source is locked again during enqueue.
func ResolveAgentFix(ctx context.Context, mgr *fleet.DatabaseManager, db string,
	ask agentask.Ask) (agentask.Proposal, error) {
	sel, ok := resolveSingleDatabaseRequestPool(mgr, db)
	if !ok || sel.pool == nil || sel.name != db {
		return agentask.Proposal{}, errNoDatabasePool
	}
	unavailable := agentask.Proposal{Title: "There is no single supported fix for this issue."}
	id := 0
	if ask.Kind == "drop_index" {
		err := sel.pool.QueryRow(ctx, `SELECT min(id) FROM sage.findings WHERE status='open'
 AND category<>'agent_ask' AND object_identifier=$1
 AND recommended_sql ILIKE 'DROP INDEX CONCURRENTLY %' HAVING COUNT(*)=1`, ask.Object).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return agentask.Proposal{Title: "There is no reviewed removal for this index."}, nil
		}
		if err != nil {
			return agentask.Proposal{}, err
		}
	} else {
		q := url.Values{"id": {ask.IssueID}}
		if n, err := strconv.Atoi(ask.IssueID); err == nil && n > 0 {
			q = url.Values{"finding": {ask.IssueID}}
		}
		row, found, err := readIssue(ctx, mgr, sel, q)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !found {
			return unavailable, nil
		}
		if err != nil {
			return agentask.Proposal{}, err
		}
		if len(row.ActionCandidates) != 1 || row.ActionCandidates[0].BlockedReason != "" {
			return unavailable, nil
		}
		id, ok = caseFindingID(row)
		if !ok {
			return unavailable, nil
		}
	}
	return resolveAction(ctx, mgr, sel, id)
}

func resolveAction(ctx context.Context, mgr *fleet.DatabaseManager, sel namedPool,
	id int) (agentask.Proposal, error) {
	p := agentask.Proposal{Finding: id, Feature: "index"}
	err := sel.pool.QueryRow(ctx, `SELECT title,COALESCE(object_identifier,''),
 recommended_sql,COALESCE(rollback_sql,'') FROM sage.findings WHERE id=$1
 AND status='open' AND category<>'agent_ask' AND recommended_sql IS NOT NULL`, id).
		Scan(&p.Title, &p.Target, &p.SQL, &p.Undo)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentask.Proposal{Title: "The issue changed."}, nil
	}
	if err != nil {
		return agentask.Proposal{}, err
	}
	p.Kind = executor.ActionTypeForSQL(p.SQL)
	if p.Undo == "" || p.Kind != "create_index_concurrently" && p.Kind != "drop_unused_index" {
		return agentask.Proposal{Title: "This fix needs review on its issue page."}, nil
	}
	if p.Kind == "drop_unused_index" {
		inst := mgr.GetInstance(sel.name)
		if inst == nil || inst.Executor == nil {
			return agentask.Proposal{}, errNoDatabasePool
		}
		a := store.QueuedAction{Status: "pending", FindingID: id, ProposedSQL: p.SQL, RollbackSQL: p.Undo}
		if err = inst.Executor.CheckQueuedIndexDrop(ctx, a); err != nil {
			if errors.Is(err, executor.ErrIndexDropRefused) {
				return agentask.Proposal{Title: "The index is still needed or lacks safe removal evidence."}, nil
			}
			return agentask.Proposal{}, err
		}
	}
	return p, nil
}
