package analyzer

import (
	"fmt"
	"sort"
	"time"

	"github.com/pg-sage/sidecar/internal/copies"
)

func copyName(x copies.Seen) string {
	id := "replica:"
	if x.Kind != "standby" {
		id = x.Kind + ":"
	}
	return id + x.Name + "@" + x.Addr
}

func copyFindings(s *copies.Status) []Finding {
	var out []Finding
	for _, x := range s.Rows {
		if x.Retired {
			continue
		}
		key := copyName(x)
		details := func() map[string]any {
			return map[string]any{"kind": x.Kind, "name": x.Name, "addr": x.Addr, "last_seen": x.Last,
				"application_name": x.Name, "client_addr": x.Addr, "replica": x.Name,
				"first_seen": x.First, "lag_seconds": x.LagSeconds}
		}
		if x.Gone {
			out = append(out, Finding{Category: "copy_gone", ObjectType: "replication",
				ObjectIdentifier: key, Severity: "warning", Detail: details(),
				Title:          fmt.Sprintf("Lost contact with %s", x.Name),
				Recommendation: "Check the copy and reconnect it. If you removed it, record that here."})
		}
		if x.Lagging && !x.Gone && x.Last.Equal(s.At) && x.LagSeconds >= 300 {
			out = append(out, Finding{Category: "replication_lag", ObjectType: "replication",
				ObjectIdentifier: key, Severity: "warning", Detail: details(),
				Title: fmt.Sprintf("%s is %s behind", x.Name,
					(time.Duration(x.LagSeconds) * time.Second).Round(time.Minute)),
				Recommendation: "Check replay progress and network connectivity on the copy."})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ObjectIdentifier < out[j].ObjectIdentifier })
	return out
}

func (a *Analyzer) holdCopyLag(s *copies.Status) {
	for _, x := range s.Rows {
		if !x.Retired && (x.Gone || !x.Last.Equal(s.At) || x.LagSeconds < 0) {
			a.eval.keep("replication_lag", copyName(x))
		}
	}
}
