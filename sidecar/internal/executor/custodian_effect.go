package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (r *custodianRun) beginCustodianEffect(ctx context.Context, d ActionPolicyDecision) (
	context.Context, map[string]any, error) {
	e, sql := r.executor, r.proposal.SQL
	before := e.approvalSnapshot(ctx, d, nil)
	before["feature"], before["targets"] = r.proposal.Feature, r.proposal.TargetObjects
	if err := r.validateCustodianEffect(ctx, d, before); err != nil {
		return ctx, nil, err
	}
	ctx, err := r.prepareCustodianDrop(ctx, before)
	if err != nil {
		return ctx, nil, err
	}
	provider := strings.ToLower(strings.TrimSpace(e.cfg.CloudEnvironment))
	inverse := r.finding.RollbackSQL
	if isManagedProvider(provider) && isAlterSystem(sql) {
		prior, err := e.captureProviderPrior(ctx, provider, sql)
		if err != nil {
			return ctx, nil, err
		}
		before["provider"], before["provider_prior"] = provider, prior
		ctx = context.WithValue(ctx, parameterPriorKey{}, prior)
	} else {
		config, err := e.prepareConfigChange(ctx, sql)
		if err != nil {
			return ctx, nil, err
		}
		if config != nil {
			config.record(before)
			inverse = config.rollbackSQL
			r.finding.RollbackSQL = inverse
			target, err := configIdentity(ctx, e.pool, sql)
			if err != nil {
				return ctx, nil, err
			}
			before["target_incarnation"] = target
		}
		if err := e.captureEffectTarget(ctx, sql, before); err != nil {
			return ctx, nil, err
		}
	}
	_, err = e.beginEffect(ctx, specialistEffect{kind: "custodian", decision: d.DecisionID,
		operation: sql, inverse: inverse, before: before})
	return ctx, before, err
}

func (e *Executor) captureProviderPrior(ctx context.Context, provider, sql string) (
	ManagedParameterPrior, error) {
	change, err := parseManagedConfigChange(provider, sql)
	if err != nil {
		return ManagedParameterPrior{}, err
	}
	e.policyMu.RLock()
	reader, ok := e.managedConfig.(parameterReader)
	e.policyMu.RUnlock()
	if !ok {
		return ManagedParameterPrior{}, fmt.Errorf("%w: %s has no prior-state reader",
			ErrManagedConfigAdapterUnavailable, provider)
	}
	prior, err := reader.ReadParameter(ctx, change)
	if err != nil {
		return prior, fmt.Errorf("capture provider parameter: %w", err)
	}
	if prior.ReadOnly {
		return prior, ErrManagedConfigUnsupported
	}
	if prior.Source == "" || prior.Value == "" {
		return prior, errors.New("provider parameter prior value or origin is unavailable")
	}
	return prior, nil
}

// Capture the undo and the keeper before persisting any attempt.
func (r *custodianRun) prepareCustodianDrop(ctx context.Context,
	state map[string]any) (context.Context, error) {
	d, err := r.executor.planIndexDrop(ctx, r.proposal.SQL, r.proposal.Feature, r.proposal.Evidence)
	if err != nil || d == nil {
		return ctx, err
	}
	r.finding.RollbackSQL, err = d.undoOr(ctx, "")
	if err != nil {
		return ctx, err
	}
	return d.begin(ctx, state), nil
}

func (r *custodianRun) validateCustodianEffect(
	ctx context.Context, d ActionPolicyDecision, before map[string]any,
) error {
	sql := r.proposal.SQL
	if err := ValidateExecutorSQL(sql); err != nil {
		return err
	}
	if _, _, ok := parseBackendSignal(sql); ok {
		return ErrBackendApprovalRequired
	}
	if isAnalyzeStatement(sql) {
		return r.prepareAnalyze(ctx, d, before)
	}
	return nil
}
