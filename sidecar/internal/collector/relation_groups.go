package collector

// A table change can affect one parent without disturbing a different
// parent's rates. Keep parent identity on each leaf, count the children on
// the parent, and retain no history of partition lists.
type relationGroups map[*relationWindow][]*relationWindow

func (s *Snapshot) relationGroups(tables map[[2]string]*TableStats) relationGroups {
	if len(s.Partitions) == 0 {
		return nil
	}
	groups := relationGroups{}
	for _, link := range s.Partitions {
		p := tables[[2]string{link.ParentSchema, link.ParentTable}]
		c := tables[[2]string{link.ChildSchema, link.ChildTable}]
		if p == nil || p.RelID == 0 || c == nil || c == p || c.window.parent != 0 {
			if p != nil {
				p.window.broken = true
			}
			if c != nil {
				c.window.broken = true
			}
			continue
		}
		c.window.parent = p.RelID
		p.window.children++
		groups[p.window] = append(groups[p.window], c.window)
	}
	return groups
}

// Restart the whole set when any leaf loses its history. Waiting for
// independent hourly rollovers to coincide can keep it stalled forever.
func (groups relationGroups) align() {
	for parent, children := range groups {
		restart := parent.broken || parent.start.at.IsZero()
		for _, w := range children {
			if w.broken || !w.start.at.Equal(parent.start.at) || !w.next.at.Equal(parent.next.at) {
				restart = true
				break
			}
		}
		if restart {
			parent.start, parent.next = relationStart{}, relationStart{}
			for _, w := range children {
				w.start, w.next = relationStart{}, relationStart{}
			}
		}
	}
}
