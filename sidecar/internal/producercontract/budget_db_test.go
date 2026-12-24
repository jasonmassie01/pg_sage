//go:build integration

package producercontract

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/budget"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/testdb"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

type roleSource struct{ snap *collector.Snapshot }

func (s roleSource) LatestSnapshot() *collector.Snapshot { return s.snap }

// Never use or clean up a pre-existing role. The only cluster object
// created is a NOLOGIN fixture with the agent-role lock held.
func TestProducerBudgetCatalogRoundTrips(t *testing.T) {
	db, _ := plant(t)
	plantBudgetRole(t, db)
	catalog := budget.NewCatalog(db, catalogread.Default())
	name, err := catalog.CurrentDatabase(t.Context())
	if err != nil || name == "" {
		t.Fatalf("missing target %q %v", name, err)
	}
	cfg := config.DefaultConfig()
	cfg.Budgets = []config.BudgetConfig{{Name: "app", Match: config.BudgetMatch{Role: "proof_ledger"},
		Mode: "enforce", StatementTimeout: "6s",
		IdleInTransactionSessionTimeout: "5min", ConnectionLimit: 12}}
	src := roleSource{&collector.Snapshot{CollectedAt: time.Now().UTC(),
		WorkloadSessions: &collector.WorkloadSessions{Roles: []collector.WorkloadRoleStats{
			{Role: "proof_ledger", ClusterSessions: 2}}}}}
	m := budget.NewMonitor(cfg, src, budget.NewStore(db, name), catalog, name,
		func(string, string, ...any) {})
	early, err := m.Detect(t.Context())
	if err != nil || len(early) != 0 {
		t.Fatalf("premature budget %+v, err %v", early, err)
	}
	_, err = db.Exec(t.Context(), `INSERT INTO sage.budget_shadow
 (database_name,budget,definition,day,first_seen,would_cancel,would_reject,protected_cancels,worst_ms)
 SELECT database_name,budget,definition,day-i,now()-make_interval(days=>i),0,0,0,0
 FROM sage.budget_shadow CROSS JOIN generate_series(1,8)i WHERE database_name=$1`, name)
	if err != nil {
		t.Fatal(err)
	}
	all, err := m.Detect(t.Context())
	if err != nil || len(all) != 3 {
		t.Fatalf("after shadow %+v err %v", all, err)
	}
	seen := map[string]bool{}
	for _, f := range all {
		key := f.ObjectIdentifier
		if seen[key] || f.Category != budget.CategoryEnforce {
			t.Fatal(f)
		}
		seen[key] = true
		kind, read := budgetReadback(t, key)
		proof.Check(t, kind, f.RecommendedSQL, f.RollbackSQL)
		proof.RoundTrip(t, db, f.RecommendedSQL, f.RollbackSQL, read)
	}
	prior, err := catalog.RoleFacts(t.Context(), []string{"proof_ledger"})
	if err != nil || prior["proof_ledger"].ConnLimit != 17 || len(prior["proof_ledger"].Settings) != 0 {
		t.Fatalf("prior %+v err %v", prior, err)
	}
}

func plantBudgetRole(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	testdb.LockAgentRoles(t)
	if _, err := db.Exec(t.Context(),
		"CREATE ROLE proof_ledger NOLOGIN CONNECTION LIMIT 17"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := db.Exec(ctx, "DROP ROLE proof_ledger"); err != nil {
			t.Error(err)
		}
	})
}

func budgetReadback(t *testing.T, key string) (string, string) {
	t.Helper()
	const from = ` FROM pg_db_role_setting s JOIN pg_roles r ON s.setrole=r.oid
 JOIN pg_database d ON d.oid=s.setdatabase WHERE d.datname=current_database()
 AND r.rolname='proof_ledger' AND `
	switch strings.TrimPrefix(key, "proof_ledger/") {
	case "connection_limit":
		return "set_role_connection_limit", `SELECT rolconnlimit=12 FROM pg_roles
 WHERE rolname='proof_ledger' AND NOT rolcanlogin`
	case budget.SettingStatementTimeout:
		return "set_role_timeout", "SELECT EXISTS (SELECT" + from +
			"'statement_timeout=6000ms'=ANY(setconfig))"
	case budget.SettingIdleInTx:
		return "set_role_timeout", "SELECT EXISTS (SELECT" + from +
			"'idle_in_transaction_session_timeout=300000ms'=ANY(setconfig))"
	}
	t.Fatalf("unknown offer %q", key)
	return "", ""
}
