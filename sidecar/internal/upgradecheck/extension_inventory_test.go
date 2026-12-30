package upgradecheck

// Version-only comparisons treat an observed empty inventory as no offers.
func compareExtensions(installed []extension, available map[string][]string) Check {
	if available == nil {
		available = map[string][]string{}
	}
	f := briefFacts{installed: installed, available: available}
	out := f.assessExtensions(0, Target{})
	// An offered version alone does not establish a safe update path.
	if out.Status == Warn {
		out.Incomplete = true
	}
	return out
}

func unverifiedExtensions(installed []extension, why string) Check {
	f := briefFacts{installed: installed, availableWhy: why}
	return f.assessExtensions(0, Target{})
}
