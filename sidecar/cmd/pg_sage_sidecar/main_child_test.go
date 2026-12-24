package main

import (
	"os"
	"testing"
)

// Process-wide environment mutations are serialized. The real exec boundary,
// serving after a restart and concurrent teardown are tested in the child suite.
func TestMainChildDropsAllFixtureVariablesBeforeExec(t *testing.T) {
	for _, name := range mainChildDSNEnvs {
		t.Setenv(name, "fixture-only")
	}
	t.Setenv(mainChildEnv, "--config")
	if err := clearMainChildDSNs(); err != nil {
		t.Fatal(err)
	}
	for _, name := range mainChildDSNEnvs {
		if _, set := os.LookupEnv(name); set {
			t.Errorf("restart would inherit %s", name)
		}
	}
	if args := os.Getenv(mainChildEnv); args != "--config" {
		t.Fatal("restart lost its child process arguments")
	}
	if err := clearMainChildDSNs(); err != nil {
		t.Fatalf("already clean environment: %v", err)
	}
}

func TestMainChildPublishesOneExitToAllWaiters(t *testing.T) {
	c := startMainChild(t, nil, "--version")
	if code := c.wait(t, childStartTimeout); code != 0 {
		t.Fatalf("version child exit %d", code)
	}
	select {
	case <-c.done:
		if c.cmd.ProcessState == nil || !c.cmd.ProcessState.Success() {
			t.Fatal("completion published without successful exit")
		}
	default:
		t.Fatal("teardown can no longer see the exit after an earlier wait")
	}
}
