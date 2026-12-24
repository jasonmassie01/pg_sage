package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestIncidentHoldRecheckAndUndo(t *testing.T) {
	pool, ctx := requireDB(t)
	e := configTestExecutor(pool)
	table := reloptionTable(t, ctx, pool, "av_holds",
		" WITH (autovacuum_vacuum_scale_factor=0.1, autovacuum_vacuum_threshold=50,"+
			" autovacuum_vacuum_insert_scale_factor=0.1, autovacuum_vacuum_insert_threshold=50)")
	if _, err := pool.Exec(ctx, `INSERT INTO public.av_holds
		SELECT i, 'v' FROM generate_series(1,1000) g(i); ANALYZE public.av_holds`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		settings string
		block    bool
	}{
		{"scale_factor = 0.2", true},
		{"scale_factor = 0.1", false},
		{"scale_factor = 0.02", false},
		{"threshold = 51", true},
		{"insert_threshold = 51", true},
		{"insert_scale_factor = 0.2", true},
		{"insert_threshold = -1", true},
		{"scale_factor = 0.02, autovacuum_vacuum_threshold = 200", true},
		{"scale_factor = 0.02, autovacuum_vacuum_threshold = 80", false},
	} {
		sql := "ALTER TABLE " + table + " SET (autovacuum_vacuum_" + tc.settings + ")"
		err := e.admitMaintenance(ctx, sql, ActionPolicyDecision{})
		var w *WithheldError
		if tc.block {
			if !errors.As(err, &w) || w.Decision.BlockedReason != "changed_meanwhile" {
				t.Errorf("%s: want changed_meanwhile, got %v", tc.settings, err)
			}
		} else if err != nil {
			t.Errorf("%s: valid setting withheld: %v", tc.settings, err)
		}
	}
	checkIncidentHoldUndo(t, ctx, pool, table)
}

func checkIncidentHoldUndo(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string) {
	t.Helper()
	e := configTestExecutor(pool)
	sql := "ALTER TABLE " + table + " SET (autovacuum_vacuum_scale_factor = 0.02)"
	cc, err := e.prepareConfigChange(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	proposal := "ALTER TABLE " + table + " SET (autovacuum_vacuum_scale_factor = 0.05)"
	err = e.admitMaintenance(ctx, proposal, ActionPolicyDecision{})
	var w *WithheldError
	if !errors.As(err, &w) || w.Decision.BlockedReason != "changed_meanwhile" {
		t.Errorf("late approval: %v", err)
	}
	if _, err := executeRollbackSQL(ctx, pool, cc.rollbackSQL, RollbackMonitorConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, opt := range reloptions(t, ctx, pool, table) {
		if opt == "autovacuum_vacuum_scale_factor=0.1" {
			return
		}
	}
	t.Fatal("undo did not restore 0.1")
}
