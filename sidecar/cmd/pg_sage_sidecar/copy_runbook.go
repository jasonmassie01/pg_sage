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
	fmt.Fprintln(w, r.Summary)
	fmt.Fprintln(w, r.Scope)
	if r.Local.System != "" {
		fmt.Fprintf(w, "PostgreSQL %d to 19 · source %q · %d databases · scan %d ms\n",
			r.Local.SourceMajor, r.Local.System, r.Local.Required, r.ScanMS)
	}
	if r.Local.Status == upgradecheck.Block && r.Local.Summary() != r.Summary {
		fmt.Fprintln(w, r.Local.Summary())
	}
	printCopyDetails(w, r.Local, r.Summary)
	for _, c := range r.Shared {
		printPlanCheck(w, "Server", c)
	}
	for _, d := range r.Text {
		printPlanCheck(w, fmt.Sprintf("Database %q", d.Name), d.Check)
	}
	fmt.Fprintln(w, "Rehearsal steps")
	for i, step := range r.Steps {
		fmt.Fprintf(w, "%d. %s\n", i+1, step)
	}
	return w.Flush()
}

func printPlanCheck(w io.Writer, scope string, c upgradecheck.Check) {
	for _, why := range c.Skipped {
		fmt.Fprintf(w, "%s — skipped %s\n", scope, why)
	}
	if c.Status == upgradecheck.Pass && !c.Incomplete {
		return
	}
	fmt.Fprintf(w, "%s — %s (%s) — %s\n", scope, c.Title, c.Status, c.Reason)
	for _, row := range c.Rows {
		fmt.Fprint(w, "  ")
		for _, key := range []string{"source", "kind", "object_type", "object", "name",
			"qualified", "recorded", "actual", "change"} {
			if key == "name" && row["qualified"] != "" {
				continue
			}
			if v := row[key]; v != "" {
				fmt.Fprintf(w, "%s %q  ", key, v)
			} else if (key == "actual" || key == "recorded") &&
				(row["kind"] == "database" || row["kind"] == "collation") {
				fmt.Fprintf(w, "%s %q  ", key, "unavailable")
			}
		}
		fmt.Fprintln(w)
	}
	if c.Total > len(c.Rows) {
		fmt.Fprintf(w, "  Showing %d of %d. Review the remaining objects.\n", len(c.Rows), c.Total)
	}
}
