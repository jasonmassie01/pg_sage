package main

import "testing"

func TestRuntimeFollowsProviderWithoutRebuild(t *testing.T) {
	rt := standaloneDefaultsRuntime(t, "", "")
	collector := rt.newCollector()
	if rt.modelReady() || collector.CollectsConfigSnapshots() {
		t.Fatal("unconfigured startup")
	}
	next := rt.cfg.LLM
	next.Enabled = true
	next.Model = "local-example"
	next.Endpoint = "http://127.0.0.1:11434/v1"
	rt.generalLLM.Reconfigure(&next)
	if !rt.modelReady() || !rt.advisorActive() || !rt.tuningActive() ||
		!collector.CollectsConfigSnapshots() {
		t.Fatal("live connection did not activate consumers")
	}
	next.Enabled = false
	rt.generalLLM.Reconfigure(&next)
	if rt.modelReady() || collector.CollectsConfigSnapshots() {
		t.Fatal("disconnect was ignored")
	}
}
