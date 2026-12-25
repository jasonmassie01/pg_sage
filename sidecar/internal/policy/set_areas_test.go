package policy

import "testing"

func TestAreaRequirementsNeedCurrentGoodEvidence(t *testing.T) {
	t.Parallel()
	req := SetRequirements{Grades: []GradeRequirement{
		{Dimension: "recoverability", MinLetter: "B", WithinHours: 2},
		{Dimension: "security_access", MinLetter: "F", WithinHours: 1},
	}}
	if req.AreasMet(nil) || req.AreasMet(map[string]string{"backups": "cant_tell"}) ||
		!req.AreasMet(map[string]string{"backups": "good"}) {
		t.Fatal("old recovery rules must require a good backup check")
	}
	req.Areas = []AreaRequirement{{Area: "space", WithinHours: 1}}
	if req.AreasMet(map[string]string{"backups": "good"}) ||
		!req.AreasMet(map[string]string{"backups": "good", "space": "good"}) {
		t.Fatal("both rules must be met")
	}
	if err := validateRequirements(req, []string{"recoverability", "security_access"}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []AreaRequirement{{Area: "unknown", WithinHours: 3}, {Area: "speed"},
		{Area: "speed", WithinHours: maxSetHours + 1}} {
		if err := validateRequirements(SetRequirements{Areas: []AreaRequirement{v}}, nil); err == nil {
			t.Errorf("accepted bad area requirement %+v", v)
		}
	}
}
