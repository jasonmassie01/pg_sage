package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

const (
	upgradeCopyCommand = "upgrade-copy"
	copyScope          = "Scope covers local defaults, routines, uuid/bytea casts and network keys."
	copyRemaining      = "Check shared objects, source files and target behavior separately."
)

func copyHelp(w io.Writer) int {
	return writeHelp(w,
		"Usage: pg_sage upgrade-copy --socket DIR --port PORT --source-major MAJOR",
		"       --stable-copy [--database postgres] [--runbook] [--json]",
		"Run read-only checks on an isolated PostgreSQL 14 through 18 source copy for 19.",
		"Start the copy with listen_addresses empty and a private Unix socket directory.",
		"--stable-copy confirms the copy will stay isolated and unchanged during this scan.",
		"--database names the first database. Each database on the copy is checked in turn.",
		"This covers local defaults, routine settings, uuid/bytea casts and network keys.",
		"--runbook adds shared, startup and text checks plus steps for a pg_upgrade rehearsal.",
		"It does not start an upgrade. Exit 0 only covers the requested checks.",
		"Exit 1 means blockers. Exit 2 means incomplete evidence or review needed.",
		"Invalid options exit 64. Output failures exit 74.")
}

// A leading zero in a copied port must never select an octal port.
func copyDecimal(dst *int) func(string) error {
	return func(value string) error {
		n, err := strconv.ParseUint(value, 10, 16)
		if err == nil {
			*dst = int(n)
		}
		return err
	}
}

func runCopy(args []string, out, diag io.Writer) int {
	var o upgradecheck.CopyOptions
	flags := flag.NewFlagSet(upgradeCopyCommand, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.Socket, "socket", "", "Unix socket directory")
	flags.Func("port", "source port", copyDecimal(&o.Port))
	flags.Func("source-major", "PostgreSQL source major", copyDecimal(&o.SourceMajor))
	flags.StringVar(&o.Database, "database", "postgres", "initial database")
	flags.BoolVar(&o.StableCopy, "stable-copy", false, "copy is isolated and stable")
	jsonOut := flags.Bool("json", false, "print evidence as JSON")
	plan := flags.Bool("runbook", false, "include source and rehearsal checks")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		copyHelp(diag)
		return 64
	}
	if err := o.Validate(); err != nil {
		fmt.Fprintf(diag, "upgrade-copy: %s. Run pg_sage upgrade-copy --help.\n", err)
		return 64
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *plan {
		return writeRunbook(out, upgradecheck.ScanRunbook(ctx, o), *jsonOut)
	}
	return writeCopyReport(out, upgradecheck.ScanCopy(ctx, o), *jsonOut)
}

func writeCopyReport(out io.Writer, r upgradecheck.CopyReport, jsonOut bool) int {
	if jsonOut {
		payload := struct {
			upgradecheck.CopyReport
			Sentence string `json:"summary"`
			Scope    string `json:"scope"`
		}{r, r.Summary(), copyScope + " " + copyRemaining}
		if err := json.NewEncoder(out).Encode(payload); err != nil {
			return 74
		}
	} else if err := printCopy(out, r); err != nil {
		return 74
	}
	switch {
	case !r.Complete:
		return 2
	case r.Status == upgradecheck.Block:
		return 1
	case r.Status == upgradecheck.Pass:
		return 0
	default:
		return 2
	}
}

func printCopy(out io.Writer, r upgradecheck.CopyReport) error {
	w := bufio.NewWriter(out)
	summary := r.Summary()
	fmt.Fprintln(w, summary)
	printCopyDetails(w, r, summary)
	fmt.Fprintln(w, copyScope)
	fmt.Fprintln(w, copyRemaining)
	for _, check := range r.RehearsalChecks {
		fmt.Fprintln(w, check)
	}
	return w.Flush()
}

func printCopyDetails(w io.Writer, r upgradecheck.CopyReport, summary string) {
	if r.Problem != "" && r.Problem != summary {
		fmt.Fprintln(w, r.Problem)
	}
	if !r.Complete && r.Problem != "" && len(r.Databases) > 0 {
		fmt.Fprintln(w, "Closing inventory did not confirm the same server and database list.")
	}
	for _, db := range r.ClosingConflicts {
		fmt.Fprintf(w, "Database %q — %s\n", db.Name, db.Gap)
	}
	for _, db := range r.Databases {
		detail := db.Gap
		if !r.Complete {
			detail = fmt.Sprintf("%d of 4 local checks completed.", db.CompletedChecks())
			if db.Gap != "" {
				detail += " " + db.Gap
			}
		}
		if detail != "" {
			fmt.Fprintf(w, "Database %q — %s\n", db.Name, detail)
		}
		for _, c := range db.Checks {
			if c.Status == upgradecheck.Pass {
				continue
			}
			fmt.Fprintf(w, "Database %q — %s (%d) — %s\n", db.Name, c.Title, c.Total, c.Reason)
			for _, row := range c.Rows {
				fmt.Fprintf(w, "  %q", row["object"])
				if name := row["name"]; name != "" {
					fmt.Fprintf(w, " — %q", name)
				}
				fmt.Fprintln(w)
			}
			if c.Total > len(c.Rows) {
				fmt.Fprintf(w, "  Showing %d of %d. Review the remaining objects.\n", len(c.Rows), c.Total)
			}
		}
	}
}
