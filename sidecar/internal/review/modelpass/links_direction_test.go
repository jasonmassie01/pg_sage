package modelpass

import "testing"

// Pure votes use no shared state. A database is not involved.
func TestLinkVotesKeepDirectedEndpoints(t *testing.T) {
	for _, rel := range []string{"depends_on", "supersedes", "conflicts", "related"} {
		a := linkItem{A: "x", B: "y", Relation: rel}
		b := linkItem{A: "y", B: "x", Relation: rel}
		answers := []checked{{links: []linkItem{a, a}}, {links: []linkItem{b}}}
		got := linksOf(answers, 2)
		if rel == "depends_on" || rel == "supersedes" {
			if len(got) != 0 {
				t.Errorf("opposite %s got consensus: %+v", rel, got)
			}
		} else if len(got) != 1 || got[0].Votes != 2 {
			t.Errorf("symmetric %s: %+v", rel, got)
		}
		both := linksOf([]checked{{links: []linkItem{b}}, {links: []linkItem{b}}}, 2)
		if len(both) != 1 || both[0].A != "y" || both[0].B != "x" {
			t.Errorf("changed %s: %+v", rel, both)
		}
	}
}
