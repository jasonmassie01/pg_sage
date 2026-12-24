package config

import (
	"sync"
	"testing"
)

// Snapshots are in-memory only. There is no parser or database at this boundary.
func TestClonedSettingsDoNotMutateCurrentMonitoring(t *testing.T) {
	if Clone(nil) != nil {
		t.Fatal("nil config produced a snapshot")
	}
	current := DefaultConfig()
	current.Analyzer.DisabledRules = []string{"migration:*"}
	current.oldSettings = []KeyNote{{Key: "advisor.enabled"}}
	current.SetSkippedGroups([]SkippedGroup{{Keys: []string{"advisor.enabled"}}})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copy := Clone(current)
			copy.Analyzer.DisabledRules[0] = "advisor:*"
			copy.oldSettings[0].Key = "tuner.enabled"
			copy.skippedGroups[0].Keys[0] = "advisor.memory_enabled"
		}()
	}
	wg.Wait()

	if current.Analyzer.DisabledRules[0] != "migration:*" ||
		current.oldSettings[0].Key != "advisor.enabled" || current.skippedGroups[0].Keys[0] != "advisor.enabled" {
		t.Fatal("a derived snapshot mutated the source")
	}
}
