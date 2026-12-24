package api

import (
	"github.com/pg-sage/sidecar/internal/fleet"
	"testing"
)

func TestFullDiskVisibleEvenIfIssueCouldNotBeStored(t *testing.T) {
	row := fleet.DatabaseStatus{Name: "shop", Status: &fleet.InstanceStatus{
		Connected: true, WriteProblem: "Postgres could not save because the disk is full."}}
	got := homeDatabase(row)
	if got.State != "act_now" || got.Sentence != row.Status.WriteProblem || got.Count != 1 {
		t.Fatal(got)
	}
	row.Status.WriteProblem = ""
	if homeDatabase(row).State == "act_now" {
		t.Fatal("stale pressure")
	}
}
