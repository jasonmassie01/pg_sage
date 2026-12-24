package action

import (
	"context"
	"errors"
	"time"

	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// abandonedAfter is how long a proposal may stay executing before the
// service assumes the run died (a crash between claim and record). The
// signal may or may not have been sent; it is never retried.
const abandonedAfter = 5 * time.Minute

// Run proposes, syncs approvals and verifies recovery until ctx ends.
func (a *ActionService) Run(ctx context.Context) {
	var pace actionPace
	t := time.NewTimer(a.cfg.PollInterval)
	defer t.Stop()
	for {
		active, err := a.pass(ctx)
		if err != nil && ctx.Err() == nil {
			a.logFn("WARN", "sre: db %q: action pass: %v", a.svc.Name(), err)
		}
		t.Reset(pace.next(a.cfg.PollInterval, active, err))
		select {
		case <-a.svc.Coordinator().ActionReady():
			pace.empty = 0
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type actionPace struct{ empty int }

func (p *actionPace) next(fast time.Duration, active bool, err error) time.Duration {
	if active || err != nil {
		p.empty = 0
		return fast
	}
	p.empty = min(p.empty+1, 3)
	if p.empty == 3 {
		return max(fast, time.Minute)
	}
	return fast
}

// Tick runs one pass: automatic proposals (and approval requests) for
// newly concluded investigations, approval decisions made in the queue,
// due recovery samples, abandoned executions and stranded maintenance runs.
func (a *ActionService) Tick(ctx context.Context) error {
	_, err := a.pass(ctx)
	return err
}

// pass also reports pending work so an idle reader cannot delay recovery.
func (a *ActionService) pass(ctx context.Context) (bool, error) {
	var active bool
	scope, err := a.scope(ctx)
	if err != nil {
		return false, err
	}
	var errs []error
	if a.cfg.Proposals {
		errs = append(errs, a.autoPropose(ctx, scope, &active))
	}
	errs = append(errs, a.syncRequested(ctx, scope, &active), a.verifyDue(ctx, scope, &active),
		a.markAbandoned(ctx, scope, &active))
	if a.maintenance != nil {
		errs = append(errs, a.maintenance.Reconcile(ctx))
	}
	return active, errors.Join(errs...)
}

// autoPropose proposes for concluded lock and connection investigations
// that have none yet, and requests approval when the policy would allow
// the approved action.
func (a *ActionService) autoPropose(ctx context.Context, scope sre.Scope, active *bool) error {
	rows, err := a.st.Pool().Query(ctx, `SELECT i.id::text FROM sage.sre_investigations i
		WHERE i.deployment_id = $1 AND i.database_id = $2 AND i.state = 'concluded'
		  AND i.trigger_kind IN ('lock_blocking', 'connection_pressure')
		  AND i.concluded_at > now() - make_interval(secs => $3)
		  AND NOT EXISTS (SELECT 1 FROM sage.sre_action_proposals p
		      WHERE p.deployment_id = i.deployment_id AND p.database_id = i.database_id
		        AND p.investigation_id = i.id)
		ORDER BY i.concluded_at LIMIT 10`, string(scope.DeploymentID),
		string(scope.DatabaseID), a.cfg.ApprovalTTL.Seconds())
	if err != nil {
		return a.observe(sre.StoreError(ctx, "pending proposals", err))
	}
	ids, err := textColumn(rows)
	if err != nil {
		return a.observe(sre.StoreError(ctx, "pending proposals", err))
	}
	var errs []error
	for _, id := range ids {
		*active = true
		p, err := a.Propose(ctx, sre.UUID(id), systemActor)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if p.State == ProposalProposed && a.cfg.RequestApproval && p.Policy.allows() {
			if _, err := a.RequestExecution(ctx, p.ID, systemActor); err != nil &&
				!errors.Is(err, ErrPolicyBlocked) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// syncRequested applies decisions made in the approval queue (a denial
// in the UI or chat, an expiry) to requested proposals.
func (a *ActionService) syncRequested(ctx context.Context, scope sre.Scope, active *bool) error {
	ps, err := a.ps.list(ctx, scope, `state = 'requested' ORDER BY updated_at
		LIMIT 50`)
	if err != nil {
		return a.observe(err)
	}
	var errs []error
	for _, p := range ps {
		*active = true
		errs = append(errs, a.SyncProposal(ctx, p))
	}
	return errors.Join(errs...)
}

// SyncProposal applies a requested proposal's queue decision now (ChatOps
// calls it right after a denial): a rejection denies it, an expiry expires
// it, and an item the approval flow blocked (the policy withdrew it before
// the approval) refuses it with the reason. Nothing is signalled.
func (a *ActionService) SyncProposal(ctx context.Context, p Proposal) error {
	if p.State != ProposalRequested || p.QueueID <= 0 {
		return nil
	}
	st, err := a.queue.Status(ctx, p.QueueID)
	if err != nil {
		return err
	}
	if _, ok := queueOutcomes[st.Status]; !ok {
		return nil
	}
	_, err = a.ps.mutate(ctx, p.Scope, p.ID,
		[]ProposalState{ProposalRequested}, systemActor,
		func(q *Proposal) ([]actionEvent, error) {
			return []actionEvent{applyQueueOutcome(q, st)}, nil
		})
	if errors.Is(err, ErrProposalState) {
		return nil
	}
	if err != nil {
		return a.observe(err)
	}
	a.resolveItem(ctx, p)
	return nil
}

// queueOutcomes maps a closed approval item to the proposal's end state.
var queueOutcomes = map[string]ProposalState{"rejected": ProposalDenied,
	"expired": ProposalExpired, "blocked": ProposalRefused,
	"resolved_ephemeral": ProposalRefused}

func applyQueueOutcome(q *Proposal, st QueueStatus) actionEvent {
	state := queueOutcomes[st.Status]
	q.State, q.Detail = state, st.Reason
	if state == ProposalRefused {
		q.Reason = ReasonPolicyWithheld
		return actionEvent{typ: "action_refused", payload: map[string]any{
			"proposal_id": string(q.ID), "reason": string(q.Reason), "detail": st.Reason,
			"queue_id": q.QueueID, "signalled": false}}
	}
	payload := map[string]any{"proposal_id": string(q.ID), "queue_id": q.QueueID,
		"decision": map[ProposalState]string{ProposalDenied: "denied",
			ProposalExpired: "expired"}[state]}
	if st.DecidedBy > 0 {
		now := time.Now()
		q.DecidedBy, q.DecidedAt = st.DecidedBy, &now
		payload["decided_by"] = st.DecidedBy
	}
	return actionEvent{typ: "action_decided", payload: payload}
}

// verifyDue takes due recovery samples.
func (a *ActionService) verifyDue(ctx context.Context, scope sre.Scope, active *bool) error {
	ps, err := a.ps.list(ctx, scope, `recovery_state = 'observing'
		AND next_sample_at IS NOT NULL ORDER BY next_sample_at LIMIT 20`)
	if err != nil {
		return a.observe(err)
	}
	var errs []error
	for _, p := range ps {
		*active = true
		if p.Recovery.NextSampleAt.After(a.now()) {
			continue
		}
		errs = append(errs, a.sampleRecovery(ctx, p))
	}
	return errors.Join(errs...)
}

// sampleRecovery takes one fresh sample and decides the verdict when it
// can.
func (a *ActionService) sampleRecovery(ctx context.Context, p Proposal) error {
	if p.Target == nil {
		return nil
	}
	res := a.targets.Run(probes.WithCaller(ctx, probes.CallerActionTarget),
		probes.RecoverySample, probes.Args{PID: p.Target.PID,
			BackendStart: p.Target.BackendStart})
	rows, err := probes.RecoveryRows(res)
	if err != nil && res.Status.Usable() {
		res.Status, res.Reason = probes.StatusError, "unreadable: "+err.Error()
	}
	sample := summarizeSample(res, rows, *p.Target, p.Baseline, p.Recovery.StartedAt)
	out, err := a.ps.mutate(ctx, p.Scope, p.ID, []ProposalState{p.State},
		systemActor, func(q *Proposal) ([]actionEvent, error) {
			return a.applySample(q, sample), nil
		})
	if err != nil {
		return a.observe(err)
	}
	if out.Recovery.State != RecoveryObserving {
		a.closeVerification(ctx, out)
	}
	return nil
}

// applySample adds a sample and, when the record is decided, the verdict.
func (a *ActionService) applySample(q *Proposal, s RecoverySample) []actionEvent {
	q.Recovery.add(s)
	events := []actionEvent{{typ: "recovery_sample", payload: map[string]any{
		"proposal_id": string(q.ID), "sample": s}}}
	state, verdict := evaluateRecovery(q.Family, q.Baseline, q.Recovery, a.cfg, a.now())
	if state == RecoveryObserving {
		q.Recovery.NextSampleAt = a.now().Add(a.cfg.RecoveryInterval)
		return events
	}
	q.Recovery.State, q.Recovery.Verdict, q.Recovery.DecidedAt = state, verdict, time.Now()
	return append(events, actionEvent{typ: "recovery_verdict", payload: map[string]any{
		"proposal_id": string(q.ID), "state": string(state), "verdict": verdict,
		"attribution": q.Recovery.Attribution, "samples": len(q.Recovery.Samples)}})
}

// closeVerification records the verdict on the approval item and the
// executor's verification.
func (a *ActionService) closeVerification(ctx context.Context, p Proposal) {
	queueStatus, execVerdict := queueVerification(p.Recovery.State)
	if p.QueueID > 0 {
		if err := a.queue.SetVerification(ctx, p.QueueID, queueStatus); err != nil {
			a.logFn("WARN", "sre: proposal %s: recording the verification failed: %v",
				p.ID, err)
		}
	}
	rec, ok := a.exec.(recoveryRecorder)
	if !ok || p.ActionLogID <= 0 {
		return
	}
	if err := rec.RecordRecoveryVerdict(ctx, p.ActionLogID, execVerdict,
		p.Recovery.Verdict); err != nil {
		a.logFn("WARN", "sre: proposal %s: closing action %d's verification failed: %v",
			p.ID, p.ActionLogID, err)
	}
}

// markAbandoned turns runs that died between claim and record into
// uncertain outcomes and verifies recovery; it never retries the signal.
func (a *ActionService) markAbandoned(ctx context.Context, scope sre.Scope, active *bool) error {
	ps, err := a.ps.list(ctx, scope, `state = 'executing'
		AND updated_at < now() - make_interval(secs => $3) LIMIT 10`,
		abandonedAfter.Seconds())
	if err != nil {
		return a.observe(err)
	}
	var errs []error
	for _, p := range ps {
		*active = true
		_, err := a.ps.mutate(ctx, scope, p.ID,
			[]ProposalState{ProposalExecuting}, systemActor,
			func(q *Proposal) ([]actionEvent, error) {
				q.State, q.Reason = ProposalUncertain, ReasonExecutionError
				q.Detail = "the run ended without recording its outcome; the cancel " +
					"may or may not have been sent and is never retried"
				q.Recovery = a.startRecovery(AttributionUnknown)
				return []actionEvent{{typ: "action_failed", payload: map[string]any{
					"proposal_id": string(q.ID), "outcome": "uncertain"}}}, nil
			})
		errs = append(errs, a.observe(err))
	}
	return errors.Join(errs...)
}
