package testdb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ci-23 guard: the tests that measure state every other package moves on
// the shared server (the xmin horizon an emergency freeze needs, the
// pg_stat_statements rows a collection reads) hold the exclusive server
// (testdb.Exclusive, directly or through a package helper) and never take
// the shared server's fixture helper as well.
//
// No concurrent-access tests: the guard parses files and keeps no shared
// state. No state transitions: it is a pure scan.

// exclusiveMeasurer names one test that must hold the exclusive server,
// and the shared-server helpers it must not call itself.
type exclusiveMeasurer struct {
	dir, test string
	shared    []string
}

// exclusiveMeasurers are the measuring tests moved to the exclusive server
// (ci-13, ci-23, and the XID ages, freezes, reindexes, walsenders, WAL,
// I/O statistics, settings and session counts other packages move on the
// shared one).
var exclusiveMeasurers = []exclusiveMeasurer{
	{"cmd/pg_sage_sidecar", "TestFreezeRouteRedTableExecutesVerifiesAndCredits",
		[]string{"autonomyPool"}},
	{"cmd/pg_sage_sidecar", "TestFreezeRoutePartitionedParentNeverProposedLeafIs",
		[]string{"autonomyPool"}},
	{"cmd/pg_sage_sidecar", "TestFreezeRouteRedTOASTProposesAndCreditsTheOwner",
		[]string{"autonomyPool"}},
	{"cmd/pg_sage_sidecar", "TestFreezeRedTableRecordsWraparoundBypassDecision",
		[]string{"autonomyPool"}},
	{"cmd/pg_sage_sidecar", "TestFreezeHolderYoungerThanTheTableStillFreezes",
		[]string{"autonomyPool"}},
	{"cmd/pg_sage_sidecar", "TestFreezeHolderFiftyTablesOneDecisionNoFutileVacuum",
		[]string{"autonomyPool"}},
	{"internal/agentguard/broker", "TestActivityAttributesEveryStatementByRole",
		[]string{"newFixture", "livePool"}},
	{"internal/agentguard/broker", "TestActivityFallsBackWhenEntriesAreMissing",
		[]string{"newFixture", "livePool"}},
	{"internal/agentguard/broker", "TestPathActivityAfterReads",
		[]string{"newFixture", "livePool"}},
	{"internal/analyzer", "TestSubscriptionRouteResetAfterSchedule", []string{"newRouteStores"}},
	{"internal/analyzer", "TestSubscriptionRouteFreshCriticalAfterReset",
		[]string{"newRouteStores"}},
	{"internal/analyzer", "TestSubscriptionRouteFreshCountersPreserveReceipts",
		[]string{"newRouteStores"}},
	{"internal/analyzer", "TestWraparoundFreeze_PartitionedTreeOnRealPostgres", nil},
	{"internal/autonomy", "TestFreezeEmergencyProfileLifecycleOnRealPostgres",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHoldersNameAnIdleWriterByItsXID",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHoldersOneProposalForFiftyRedTablesLive",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHoldersEscalatePreparedTransactions",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeScanReadsHoldersAndHorizonsAtOneAgeReference",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestWALLiveLogicalSlotWithProviderCapacity",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHolderActiveAgainIsCanceledFromItsCurrentState",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHolderThatCommittedIsNotSignalled",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHolderInANewTransactionIsNotSignalled",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHolderNamedProtectedSinceIsEscalated",
		[]string{"requireAutonomyDB"}},
	{"internal/autonomy", "TestFreezeHolderNowInALazyVacuumIsNotSignalled",
		[]string{"requireAutonomyDB"}},
	{"internal/changeplan", "TestGateT5_ThreeStepPlanRevertsTheInjectedRegression",
		[]string{"planPool"}},
	{"internal/collector", "TestCollectTables_ToastOlderThanHeapReadsToastAge",
		[]string{"testPool"}},
	{"internal/collector", "TestCollectTables_GoldenAgainstLegacyView",
		[]string{"testPool"}},
	{"internal/collector", "TestCollectTables_SizesAreEstimatesOutsideTopN",
		[]string{"testPool"}},
	{"internal/collector", "TestConnectionLimitClientBackendsExcludeBackgroundProcesses",
		[]string{"sageCollector", "testPool"}},
	{"internal/collector", "TestReadQueryCounters_OwnIDsLeftOutOfMeanAndIO",
		[]string{"textTestDB", "testPool"}},
	{"internal/collector", "TestCollect_TenSteadyCyclesReadTextsAtMostOnce",
		[]string{"textTestDB", "testPool"}},
	{"internal/collector", "TestCollectQueries_ExtensionOutsideSearchPath",
		[]string{"schemaPool"}},
	{"internal/collector", "TestCollectQueries_MatchesLegacySingleRead",
		[]string{"textTestDB", "testPool"}},
	{"internal/collector", "TestPreflightEvidenceResetAfterRegrowth",
		[]string{"testPool"}},
	{"internal/collector", "TestPersist_BytesPerHourReal5000Indexes",
		[]string{"testPool"}},
	{"internal/executor", "TestOutcome_VacuumFreezeVerifiedByXIDAge",
		[]string{"requireDB"}},
	{"internal/executor", "TestReadFreezeHorizonUsesTheTablesReloption",
		[]string{"requireDB"}},
	{"internal/executor", "TestReadFreezeHorizonWithoutReloptionUsesTheSettings",
		[]string{"requireDB"}},
	{"internal/executor", "TestOutcome_VacuumVerifiedByDeadTuples",
		[]string{"requireDB"}},
	{"internal/executor", "TestCustodianFreezeCreditsNearMissWhenRedTableReturnsToGreen",
		[]string{"requireDB"}},
	{"internal/optimizer", "TestAdmit_SearchPathStatementsVerifyAppIndex", []string{"spPool"}},
	{"internal/optimizer", "TestHypoPGReplacementRejectsGuardedRegression",
		[]string{"newHideFixture", "hypopgSessionPool", "connectTestDB"}},
	{"internal/sre", "TestStatementExplainer_RefusesWritesAndNeverRunsThem",
		[]string{"liveStore"}},
	{"internal/sre", "TestStatementExplainer_StaysFastWithManyLongStatements",
		[]string{"liveStore"}},
	{"internal/sre/probes", "TestCatalog_ReplicationProbesOnAPrimaryWithoutReplicas",
		[]string{"livePool"}},
	{"internal/sre/probes", "TestCatalog_WALRunwayReadsPositionAndSettings",
		[]string{"livePool"}},
	{"internal/sre/slo", "TestReplicationLagProxy_NoReplicas",
		[]string{"livePool"}},
	{"internal/verify", "TestIndexFootprintBeforeAndAfterReindex",
		[]string{"verifyIntegrationPool"}},
	{"internal/verify", "TestIndexFootprintIgnoresASnapshotInAnotherDatabase",
		[]string{"verifyIntegrationPool"}},
	{"internal/verify", "TestWaitSnapshotsPastNowSeesASnapshotInItsOwnDatabase",
		[]string{"verifyIntegrationPool"}},
	{"internal/verify", "TestSnapshotsPastNowSeesAnIdleWritersXID",
		[]string{"verifyIntegrationPool"}},
	{"internal/verify", "TestSnapshotsPastNowSeesABackendStillLoggingIn",
		[]string{"verifyIntegrationPool"}},
}

// measurerProblems reports each measurer that is missing, does not reach
// testdb.Exclusive, or calls one of its shared-server helpers directly.
func measurerProblems(idx *resetLintIndex, measurers []exclusiveMeasurer) []string {
	var out []string
	for _, m := range measurers {
		f := idx.function(m.dir, m.test)
		switch {
		case f == nil:
			out = append(out, m.dir+"."+m.test+": not found")
		case !f.exclusive:
			out = append(out, m.dir+"."+m.test+": does not hold the exclusive server")
		default:
			for _, name := range idx.directCalls(f) {
				for _, shared := range m.shared {
					if name == shared {
						out = append(out, m.dir+"."+m.test+": also calls the shared-server "+
							"helper "+shared)
					}
				}
			}
		}
	}
	return out
}

// function returns the top-level (non-method) function name in dir.
func (idx *resetLintIndex) function(dir, name string) *lintFunc {
	for _, f := range idx.funcs {
		if f.dir == dir && f.name == name && !f.method {
			return f
		}
	}
	return nil
}

// directCalls lists the bare callee names f calls itself.
func (idx *resetLintIndex) directCalls(f *lintFunc) []string {
	var out []string
	for _, c := range idx.calls {
		if c.caller == f && c.ident != "" {
			out = append(out, c.ident)
		}
	}
	return out
}

func TestExclusiveMeasurersHoldTheExclusiveServer(t *testing.T) {
	root, modulePath := sidecarModule(t)
	idx, err := indexResetLint(root, modulePath, moduleLintFiles)
	if err != nil {
		t.Fatalf("index the module's tests: %v", err)
	}
	if problems := measurerProblems(idx, exclusiveMeasurers); len(problems) != 0 {
		t.Fatalf("measuring tests on the shared server:\n  %s",
			strings.Join(problems, "\n  "))
	}
}

const measurerFixture = `package a

import "example.com/resetlint/internal/testdb"

func held(t T) string { return testdb.Exclusive(t, "x") }
func shared(t T) string { return "" }

func TestHeld(t T)    { _ = held(t) }
func TestDirect(t T)  { _ = open(testdb.Exclusive(t, "x")) }
func TestShared(t T)  { _ = shared(t) }
func TestBoth(t T)    { _ = held(t); _ = shared(t) }
func (T) TestMethod() { _ = held(nil) }
`

// Happy path, invalid input and nil: the guard accepts a test that holds
// the server through a helper or directly, and reports one that does not,
// one that also takes the shared helper, a method of that name (not a
// test) and a missing test, each by name.
func TestMeasurerProblemsReportsEachWrongTest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte(measurerFixture),
		0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	idx, err := indexResetLint(filepath.Dir(dir), resetLintFixture,
		func(string) bool { return true })
	if err != nil {
		t.Fatalf("index fixture: %v", err)
	}
	only := []string{"shared"}
	got := measurerProblems(idx, []exclusiveMeasurer{
		{"a", "TestHeld", only}, {"a", "TestDirect", only}, {"a", "TestShared", only},
		{"a", "TestBoth", only}, {"a", "TestMethod", only}, {"a", "TestGone", only},
		{"b", "TestHeld", only},
	})
	want := []string{
		"a.TestShared: does not hold the exclusive server",
		"a.TestBoth: also calls the shared-server helper shared",
		"a.TestMethod: not found",
		"a.TestGone: not found",
		"b.TestHeld: not found",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if empty := measurerProblems(idx, nil); len(empty) != 0 {
		t.Fatalf("no measurers gave problems %q, want none", empty)
	}
}
