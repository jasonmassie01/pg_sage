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
	if _, err := fmt.Fprintln(w, r.Summary); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, r.Scope); err != nil {
		return err
	}
	if r.Local.System != "" {
		_, err := fmt.Fprintf(w,
			"PostgreSQL %d to 19 · source %q · %d databases · scan %d ms\n",
			r.Local.SourceMajor, r.Local.System, r.Local.Required, r.ScanMS)
		if err != nil {
			return err
		}
	}
	if r.Local.Status == upgradecheck.Block && r.Local.Summary() != r.Summary {
		if _, err := fmt.Fprintln(w, r.Local.Summary()); err != nil {
			return err
		}
	}
	printCopyDetails(w, r.Local, r.Summary)
	for _, c := range r.Shared {
		printPlanCheck(w, "Server", c)
	}
	for _, d := range r.Text {
		printPlanCheck(w, fmt.Sprintf("Database %q", d.Name), d.Check)
	}
	if _, err := fmt.Fprintln(w, "Rehearsal steps"); err != nil {
		return err
	}
	for i, step := range r.Steps {
		if _, err := fmt.Fprintf(w, "%d. %s\n", i+1, step); err != nil {
			return err
		}
	}
	return w.Flush()
}

// The runbook's bufio.Writer retains write errors for the next write or Flush.
func printPlanCheck(w io.Writer, scope string, c upgradecheck.Check) {
	for _, why := range c.Skipped {
		if _, err := fmt.Fprintf(w, "%s — skipped %s\n", scope, why); err != nil {
			return
		}
	}
	if c.Status == upgradecheck.Pass && !c.Incomplete {
		return
	}
	_, err := fmt.Fprintf(w, "%s — %s (%s) — %s\n", scope, c.Title, c.Status, c.Reason)
	if err != nil {
		return
	}
	for _, row := range c.Rows {
		if _, err := fmt.Fprint(w, "  "); err != nil {
			return
		}
		for _, key := range []string{"source", "kind", "object_type", "object", "name",
			"qualified", "recorded", "actual", "change"} {
			if key == "name" && row["qualified"] != "" {
				continue
			}
			if v := row[key]; v != "" {
				if _, err := fmt.Fprintf(w, "%s %q  ", key, v); err != nil {
					return
				}
			} else if (key == "actual" || key == "recorded") &&
				(row["kind"] == "database" || row["kind"] == "collation") {
				_, err := fmt.Fprintf(w, "%s %q  ", key, "unavailable")
				if err != nil {
					return
				}
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return
		}
	}
	if c.Total > len(c.Rows) {
		_, err := fmt.Fprintf(w, "  Showing %d of %d. Review the remaining objects.\n",
			len(c.Rows), c.Total)
		if err != nil {
			return
		}
	}
}
