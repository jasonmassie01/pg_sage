package plan

import "slices"

// A depends_on B means B runs before A. Neither an unresolved conflict nor
// a supersession claim is an operator's decision to discard an alternative.
type dependencies struct {
	needs   map[string][]string
	blocked map[string]bool
}

func (b *builder) constraints() dependencies {
	d := dependencies{needs: map[string][]string{}, blocked: map[string]bool{}}
	for _, l := range b.in.Report.Links {
		if l.A == "" || l.B == "" {
			d.blocked[l.A], d.blocked[l.B] = true, true
			continue
		}
		switch l.Relation {
		case "related":
			continue
		case "depends_on":
			if !slices.Contains(d.needs[l.A], l.B) {
				d.needs[l.A] = append(d.needs[l.A], l.B)
			}
		default:
			d.blocked[l.A], d.blocked[l.B] = true, true
		}
	}
	return d
}

func (d dependencies) ready(id string, placed map[string]int) bool {
	for _, dep := range d.needs[id] {
		if placed[dep] == 0 {
			return false
		}
	}
	return true
}

// Stable topological order before caps. Dependencies are candidate IDs only.
// A missing/advisory predecessor never becomes ready. A second check during
// assembly defers dependents whose predecessors missed the final cut.
func (b *builder) ordered(d dependencies) []proposal {
	pending := slices.Clone(b.props)
	placed := map[string]int{}
	var out []proposal
	for len(pending) > 0 {
		before := len(pending)
		waiting := pending[:0]
		for _, p := range pending {
			id := p.info.CandidateID
			switch {
			case id != "" && (d.blocked[id] || placed[id] != 0):
				b.nextReview(p,
					"conflicting or superseding alternatives require an operator choice")
			case !d.ready(id, placed):
				waiting = append(waiting, p)
			default:
				out = append(out, p)
				if id != "" {
					placed[id] = len(out)
				}
			}
		}
		pending = waiting
		if len(pending) == before {
			for _, p := range pending {
				b.nextReview(p, "a prerequisite is missing, deferred or cyclic")
			}
			break
		}
	}
	return out
}
