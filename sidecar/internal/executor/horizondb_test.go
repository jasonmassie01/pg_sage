package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A miswired adapter must see neither a prior-state read nor a write.
type horizonAdapter struct {
	countingAdapter
	reads int
}

func (a *horizonAdapter) ReadParameter(context.Context, ManagedConfigChange) (
	ManagedParameterPrior, error,
) {
	a.reads++
	return ManagedParameterPrior{Source: "default", Value: "1GB"}, nil
}

func TestHorizonDBRefusesProviderAdapter(t *testing.T) {
	for _, provider := range []string{" HORIZONDB ", "azure-cosmos"} {
		e := newManagedConfigTestExecutor(provider)
		adapter := &horizonAdapter{}
		e.WithManagedConfigAdapter(adapter)
		proposal := managedWALProposal("1024MB")
		_, readErr := e.captureProviderPrior(t.Context(), provider, proposal.SQL)
		got, handled, err := e.applyManagedCustodianConfig(t.Context(), proposal)
		if !handled || got.InEffect || !errors.Is(err, ErrManagedConfigUnsupported) ||
			!errors.Is(readErr, ErrManagedConfigUnsupported) || adapter.calls+adapter.reads != 0 {
			t.Fatalf("%q: handled=%v result=%+v read=%v write=%v adapter=%+v",
				provider, handled, got, readErr, err, adapter)
		}
	}
}

func TestHorizonDBConfigGuidance(t *testing.T) {
	const provider = " HORIZONDB "
	if !isManagedProvider(provider) || managedConfigMechanism(provider) == ManagedServerParameter {
		t.Fatal("expected a distinct managed provider without a server parameter adapter")
	}
	e := newManagedConfigTestExecutor(provider)
	err := e.checkManagedDatabaseSetting(t.Context(), "ALTER DATABASE app SET work_mem = '64MB'")
	if !errors.Is(err, ErrManagedConfigUnsupported) || !strings.Contains(err.Error(), "HorizonDB") {
		t.Errorf("database setting reached catalog checks: %v", err)
	}
	note := managedConfigGuidance(provider, "work_mem")
	for _, want := range []string{"HorizonDB", "work_mem", "parameter group", "compute pool"} {
		if !strings.Contains(note, want) {
			t.Errorf("missing %q in %q", want, note)
		}
	}
	if strings.Contains(note, "az ") || strings.Contains(note, "flexible-server") {
		t.Errorf("wrong provider command in %q", note)
	}
}

// No concurrency cases: contracts are immutable and executors above are test-local.
func TestHorizonDBHasNoActionGrants(t *testing.T) {
	for _, name := range ContractActionTypes() {
		c, ok := ContractForActionType(name)
		if !ok || contractSupportsProvider(c, "horizondb") {
			t.Errorf("unexpected HorizonDB grant or missing contract for %s", name)
		}
	}
}
