package main

import (
	"fmt"
	"testing"
)

// These fixtures actually create managed roles. PG14/15 exercise the refusal
// path instead. No concurrency test is needed for immutable rule matching.
const guardReleaseReason = "role management needs PostgreSQL 16+; " +
	"TestEnsure_RefusedBeforePG16 covers older servers"

func guardRoleSkips(pg int) []gatedSkip {
	const pkg = "internal/agentguard"
	old := []int{14, 15}
	cases := []gatedSkip{
		{pkg + "/grants", "TestReviewedGrantRefusesAnotherDatabaseAndChangedContent",
			"agent grants need PostgreSQL 16+ (role management is posture-only below)", old},
		{pkg + "/upkeep", "TestGuardEffectStaleRevokeAttemptDoesNotBlockDriftCorrection",
			fmt.Sprintf("agent role management requires PostgreSQL 16+ (server_version_num %d)",
				pg*10000+1), old},
	}
	for _, suffix := range []string{
		"AcknowledgesEachTransition/held",
		"AcknowledgesEachTransition/pending",
		"AcknowledgesEachTransition/moved",
		"ConfirmsPendingRequest",
		"ReviewVersionExpiresAndNeverStartsAnImplicitVote",
		"ReviewVersionRejectsRewrittenFlagAfterLockWait",
		"SplitPoolBusyAndCancelled",
		"ServerMustSupplyCurrentAuthority",
		"DisabledReviewerAfterRestart",
		"ApprovalExpiresDuringLockWait",
		"StaleFleetQuorumCannotClearFlag",
		"ReviewerLockContentionFailsClosed",
		"RejectsUncommittedFlag",
		"ReplacementIsANewDecision",
		"ChangedFleetMembership",
		"MissingTargetCannotClear",
		"LegacyPendingReviewGrantsNoAuthority",
		"IgnoredLedgerTransitionCannotLiftFreeze",
		"RosterAcquisitionFailureKeepsTheCausePrivate",
	} {
		cases = append(cases, gatedSkip{pkg, "TestRelease_" + suffix, guardReleaseReason, old})
	}
	return cases
}

func TestRepoGuardSkipsRequireOldServerAndRoleFixture(t *testing.T) {
	rules := repoRules(t)
	for _, major := range allMajors {
		for _, c := range guardRoleSkips(major) {
			for _, reason := range []string{c.text, "", "no database", c.text + " | timeout"} {
				stream := skipStream(t, c.pkg, c.test, "fixture.go:42: "+reason)
				report := checkRepoAt(t, rules, major, stream)
				want := contains(c.allowed, major) && reason == c.text
				if (len(report.Allowed) == 1) != want || (len(report.Violations) == 1) == want {
					t.Fatalf("PG%d %s skip %q allowed=%d violations=%d, want allowed=%v",
						major, c.test, reason, len(report.Allowed), len(report.Violations), want)
				}
			}
		}
	}
}

func TestRepoGuardSkipsDoNotCoverUnrelatedReleases(t *testing.T) {
	rules := repoRules(t)
	// The fleet test has a separate reason for a dedicated topology.
	for _, name := range []string{"TestRelease_FleetFlagTwoPeople", "TestRelease_NewCase"} {
		stream := skipStream(t, "internal/agentguard", name, guardReleaseReason)
		report := checkRepoAt(t, rules, 14, stream)
		if len(report.Violations) != 1 || len(report.Allowed) != 0 {
			t.Errorf("%s must be rejected for an unrelated reason", name)
		}
	}
}
