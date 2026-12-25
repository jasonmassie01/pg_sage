package agentposture

import (
	"strings"
	"testing"
)

// These are stateless translations. The real database and unreadable setting
// cases run in apb_recovery_db_test and apb_recovery_test respectively.
func TestArchivingDoesNotProveRecoverability(t *testing.T) {
	for _, mode := range []string{"off", "on", "always"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, ok := selfManagedRecovery(walArchiving{
				mode: mode, commandKnown: true, libraryKnown: true,
			})
			if !ok || f.Title != "Local WAL archiving is not configured" {
				t.Fatalf("expected a configuration finding, got %+v", f)
			}
			requireContains(t, mode, f.Detail, "stream")
			requireContains(t, mode, f.Recommendation, "base backup")
			requireContains(t, mode, f.Recommendation, "restore")
			requireContains(t, mode, f.Recommendation, "continuous")
			if strings.Contains(f.Detail, "only be undone") ||
				strings.Contains(f.FixScript, "ALTER SYSTEM") {
				t.Fatalf("unverified restore limit or unsafe placeholder script: %+v", f)
			}
			if len(f.Evidence) != 1 || f.Evidence[0].Detail != "archive_mode = "+mode {
				t.Fatalf("lost observed setting: %+v", f.Evidence)
			}
		})
	}
}

func TestBackupPostureDistinguishesPartialSignalsFromRestoreHistory(t *testing.T) {
	for _, p := range []Platform{
		{Provider: "cloud-sql", Backup: &BackupPosture{
			BackupsEnabled: boolp(false), PITREnabled: boolp(true), RetentionDays: intp(30)}},
		{Provider: "rds", Backup: &BackupPosture{RetentionDays: intp(0)}},
		{Provider: "aurora", Backup: &BackupPosture{PITREnabled: boolp(false)}},
		{Provider: "neon", Backup: &BackupPosture{BackupsEnabled: boolp(false)}},
	} {
		t.Run(p.Provider, func(t *testing.T) {
			t.Parallel()
			got := providerRecovery(p)
			if len(got) != 1 || got[0].Title != "Check provider backup settings" {
				t.Fatalf("partial telemetry became a recovery verdict: %+v", got)
			}
			f := got[0]
			requireContains(t, p.Provider, f.Detail, noPITR(p.Backup))
			requireContains(t, p.Provider, f.Recommendation, "restore")
			requireContains(t, p.Provider, f.FixScript, "provider")
			if p.Provider == "rds" {
				requireContains(t, p.Provider, f.FixScript, "outage")
			}
			for _, forbidden := range []string{"cannot be undone", "apply-immediately",
				"period 7", "days=7", "03:00"} {
				if strings.Contains(f.FixScript+f.Detail, forbidden) {
					t.Errorf("prescribes an unverified change or restore limit: %+v", f)
				}
			}
		})
	}
}

func TestAgentAuditingDoesNotAssertOtherLogsAreAbsent(t *testing.T) {
	f, ok := pgauditFinding(Env{Agents: []Role{{OID: 1, Name: "app"}}}, auditState{
		preloadKnown: true, preload: "pg_stat_statements,\nALTER SYSTEM SET log_statement='none'",
	})
	if !ok || f.Object != "pgaudit" || strings.Contains(f.Detail, "only in") {
		t.Fatalf("claim about unseen audit history: %+v", f)
	}
	requireContains(t, "external trail", f.Recommendation, "logs")
	requireContains(t, "safe advice", f.FixScript, "pgaudit")
	if strings.Contains(f.FixScript, "ALTER SYSTEM") {
		t.Fatalf("preload contents leaked into copyable instructions: %s", f.FixScript)
	}
}
