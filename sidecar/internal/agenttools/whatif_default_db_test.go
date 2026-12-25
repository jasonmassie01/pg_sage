//go:build cgo

package agenttools

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestWhatIfSelectsRelevantWorkload(t *testing.T) {
	f := newFixture(t)
	f.requirePGSS()
	requireHypoPG(t, f)
	items, qid := itemsWorkload(t, f)
	f.exec("SELECT 'not a table: " + items + "'")
	tools := New(f.pool, Options{})
	req := WhatIfRequest{DDL: "CREATE INDEX ON " + items + " (category)"}
	got, err := tools.WhatIfIndex(f.ctx, req)
	require.NoError(t, err)
	require.True(t, got.Tested, "%s", got.WhyNotTested)
	require.Equal(t, []QueryID{QueryID(qid)}, got.QueryIDs)
	require.Equal(t, 1, len(got.PerQuery))
	require.True(t, got.PerQuery[0].Tested)
	require.Greater(t, got.PerQuery[0].ImprovementPct, 20.0)
	require.Equal(t, int64(0), hypotheticalCount(t, f.ctx, f.pool))
	f.exec("CREATE INDEX items_category ON " + items + " (category)")
	got, err = tools.WhatIfIndex(f.ctx, req)
	require.NoError(t, err)
	require.Equal(t, f.q("items_category"), got.AlreadyCoveredBy)
}

func TestWhatIfDefaultDoesNotGuessFromSubstrings(t *testing.T) {
	table := sqlast.QualifiedName{Schema: "app", Name: "items"}
	for sql, want := range map[string]bool{
		"SELECT * FROM app.items":                      true,
		"SELECT 'app.items'":                           false,
		"SELECT * FROM users.items":                    false,
		"SELECT * FROM app.items_archive":              false,
		"WITH items AS (SELECT 1) SELECT * FROM items": false,
		"SELECT * FROM items":                          false,
		"SELECT /* pg_sage */ * FROM app.items":        false,
	} {
		if referencesWhatIfTable(sql, table, false) != want {
			t.Errorf("%q", sql)
		}
	}
	require.True(t, referencesWhatIfTable("SELECT * FROM items", table, true))
}

func TestWhatIfNoWorkloadDoesNotClaimTested(t *testing.T) {
	f := newFixture(t)
	f.requirePGSS()
	requireHypoPG(t, f)
	f.exec("CREATE TABLE " + f.q("unseen") + "(id bigint)")
	req := WhatIfRequest{DDL: "CREATE INDEX ON " + f.q("unseen") + " (id)"}
	tools := New(f.pool, Options{})
	got, err := tools.WhatIfIndex(f.ctx, req)
	require.NoError(t, err)
	require.False(t, got.Tested)
	require.NotEmpty(t, got.WhyNotTested)
	req.QueryIDs = []QueryID{}
	_, err = tools.WhatIfIndex(f.ctx, req)
	require.ErrorIs(t, err, ErrInvalid)
}
