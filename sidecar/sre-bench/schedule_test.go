package srebench

type attemptID struct {
	scenario, arm string
	repeat        int
}

// A skip still leaves a record. The manifest and sample checks separately
// decide whether skips are acceptable. Later top-ups cannot replace base runs.
func (b benchPlan) checkSchedule(t coverageReporter, rs []Result) {
	t.Helper()
	if len(b.selected) == 0 {
		t.Errorf("no incident scenarios selected")
		return
	}
	if len(b.scoredArms()) == 0 {
		t.Errorf("no live arm ready")
		return
	}
	arms := b.scheduledArms(t)
	families := map[string]string{}
	for _, sc := range b.selected {
		if _, ok := families[sc.ID]; ok || sc.ID == "" || sc.Family == "" {
			t.Errorf("invalid or duplicate scenario %q", sc.ID)
		}
		families[sc.ID] = string(sc.Family)
	}
	first := max(b.cfg.FirstRepeat, 1)
	seen := map[attemptID]bool{}
	for _, r := range rs {
		id := attemptID{r.Scenario.ID, r.Arm, r.Repeat}
		if seen[id] {
			t.Errorf("duplicate attempt %+v", id)
		}
		if fam, ok := families[id.scenario]; !ok || fam != string(r.Scenario.Family) {
			t.Errorf("unexpected family %q for %+v", r.Scenario.Family, id)
		}
		if !arms[id.arm] || id.repeat < first {
			t.Errorf("unexpected attempt %+v", id)
		}
		seen[id] = true
	}
	for _, sc := range b.selected {
		for arm := range arms {
			for i := range max(b.cfg.Repeats, 1) {
				if !seen[attemptID{sc.ID, arm, first + i}] {
					t.Errorf("missing %s %s repeat %d", sc.ID, arm, first+i)
				}
			}
		}
	}
}

func (b benchPlan) scheduledArms(t coverageReporter) map[string]bool {
	t.Helper()
	pending := b.cfg.Pending()
	arms := map[string]bool{}
	for _, arm := range b.cfg.ArmNames() {
		if _, exists := arms[arm]; exists || arm == "" {
			t.Errorf("invalid or duplicate arm %q", arm)
		}
		_, disabled := pending[arm]
		arms[arm] = !disabled
	}
	for arm := range pending {
		delete(arms, arm)
	}
	return arms
}
