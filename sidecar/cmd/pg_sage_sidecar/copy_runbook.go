package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

func writeRunbook(out io.Writer, r upgradecheck.Runbook, asJSON bool) int {
	if asJSON {
		if err := json.NewEncoder(out).Encode(r); err != nil {
			return 74
		}
	} else if err := printRunbook(out, r); err != nil {
		return 74
	}
	if r.Complete {
		switch r.Status {
		case upgradecheck.Block:
			return 1
		case upgradecheck.Pass:
			return 0
		}
	}
	return 2
}

func printRunbook(out io.Writer, r upgradecheck.Runbook) error {
	w := bufio.NewWriter(out)
	p := copyText{out: w}
	p.printf("%s\n", r.Summary)
	p.printf("%s\n", r.Scope)
	if r.Local.System != "" {
		p.printf("PostgreSQL %d to 19 · source %q · %d databases · scan %d ms\n",
			r.Local.SourceMajor, r.Local.System, r.Local.Required, r.ScanMS)
	}
	if r.Local.Status == upgradecheck.Block && r.Local.Summary() != r.Summary {
		p.printf("%s\n", r.Local.Summary())
	}
	p.details(r.Local, r.Summary)
	if p.err != nil {
		return p.err
	}
	for _, c := range r.Shared {
		if err := printPlanCheck(w, "Server", c); err != nil {
			return err
		}
	}
	for _, d := range r.Text {
		if err := printPlanCheck(w, fmt.Sprintf("Database %q", d.Name), d.Check); err != nil {
			return err
		}
	}
	p.printf("Rehearsal steps\n")
	for i, step := range r.Steps {
		p.printf("%d. %s\n", i+1, step)
	}
	if p.err != nil {
		return p.err
	}
	return w.Flush()
}

func printPlanCheck(w io.Writer, scope string, c upgradecheck.Check) error {
	p := copyText{out: w}
	for _, why := range c.Skipped {
		p.printf("%s — skipped %s\n", scope, why)
	}
	if c.Status == upgradecheck.Pass && !c.Incomplete {
		return p.err
	}
	p.printf("%s — %s (%s) — %s\n", scope, c.Title, c.Status, c.Reason)
	for _, row := range c.Rows {
		p.printf("  ")
		for _, key := range []string{"source", "kind", "object_type", "object", "name",
			"qualified", "recorded", "actual", "change"} {
			if key == "name" && row["qualified"] != "" {
				continue
			}
			if v := row[key]; v != "" {
				p.printf("%s %q  ", key, v)
			} else if (key == "actual" || key == "recorded") &&
				(row["kind"] == "database" || row["kind"] == "collation") {
				p.printf("%s %q  ", key, "unavailable")
			}
		}
		p.printf("\n")
	}
	if c.Total > len(c.Rows) {
		p.printf("  Showing %d of %d. Review the remaining objects.\n", len(c.Rows), c.Total)
	}
	return p.err
}
