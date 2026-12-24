package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEmergencyStopWriteRejectsUnattributedOrMissingStore(t *testing.T) {
	for actor, want := range map[string]string{"": "actor is required", "tester": "no pool"} {
		got, err := WriteEmergencyStop(t.Context(), nil, true, actor)
		if err == nil || !strings.Contains(err.Error(), want) || got != (EmergencyStopState{}) {
			t.Fatalf("empty store: state=%+v err=%v, wanted %q", got, err, want)
		}
	}
}

func TestEmergencyStopWriteReturnsTheCommittedVersion(t *testing.T) {
	pool, ctx := requireDB(t)
	before, err := ReadEmergencyStop(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := SetEmergencyStop(context.Background(), pool, before.Stopped, "restore"); err != nil {
			t.Errorf("restoring initial flag: %v", err)
		}
	})
	last := before
	for _, stopped := range []bool{true, true, false} {
		got, err := WriteEmergencyStop(ctx, pool, stopped, "operator")
		if err != nil || got.Stopped != stopped || got.UpdatedBy != "operator" ||
			got.UpdatedAt.IsZero() || got.TxID == "" || got.TxID == last.TxID {
			t.Fatalf("committed version: before=%+v after=%+v err=%v", last, got, err)
		}
		read, err := ReadEmergencyStop(ctx, pool)
		if err != nil || got != read {
			t.Fatalf("read back state=%+v err=%v, wanted %+v", read, err, got)
		}
		last = got
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	missed, err := WriteEmergencyStop(cancelled, pool, true, "operator")
	if !errors.Is(err, context.Canceled) || missed != (EmergencyStopState{}) {
		t.Fatalf("cancelled write: state=%+v err=%v", missed, err)
	}
	if read, err := ReadEmergencyStop(ctx, pool); err != nil || read != last {
		t.Fatalf("cancelled write changed durable state: got=%+v err=%v", read, err)
	}
}
