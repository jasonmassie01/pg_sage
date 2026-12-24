//go:build integration

package analyzer

import (
	"github.com/pg-sage/sidecar/internal/backendguard"
	"github.com/pg-sage/sidecar/internal/config"
	"time"
)

// The cross-package contract exercises the same private rule constructors as
// the live analyzer without exposing fixture entry points in release binaries.
func ContractIdle(pid int) Finding {
	return ruleConnectionLeaks([]LeakedConn{{PID: pid, AppName: "session"}})[0]
}

func ContractSignal(root LockChain) Finding {
	f := buildActionableFinding(root, config.LockChainConfig{})
	return bindOrdinarySignals("shop", []Finding{f})[0]
}

func ContractFlip(schema, relation string, at time.Time) Finding {
	c := flipCauseT{Schema: schema, Name: relation, At: at, By: analyzedByManual}
	pair := planPair{QueryID: 51, PreviousAt: at.Add(-time.Minute), CurrentAt: at.Add(time.Minute)}
	return buildPlanFlipFinding(Finding{Severity: "warning"}, pair, c, blocksPerCall{}, nil, at)
}

func ContractLockOffer(root LockChain, w backendguard.LockWitness) Finding {
	f := buildActionableFinding(root, config.LockChainConfig{})
	signal := lockOffer{pid: root.RootBlockerPID, backend: root.RootBlockerBackendStart,
		start: root.RootBlockerSince, app: root.RootBlockerApp, queryID: root.RootBlockerQueryID,
		query: leftChars(root.RootBlockerQuery, 200), w: w}
	signal.bind(&f, "terminate")
	return bindOrdinarySignals("shop", []Finding{f})[0]
}
