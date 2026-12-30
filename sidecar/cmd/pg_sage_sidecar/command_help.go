package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

var commandGroups = []struct {
	title string
	names []string
}{
	{"Start", []string{"run", doctorSubcommand, lintMigrationSubcommand, "reset-password", "key"}},
	{"Everyday", []string{"status", planSubcommand, "approve", "apply", "explain", configSubcommand}},
	{"For DBAs and scripts", []string{pressureSubcommand, ledgerSubcommand, "history", publishSubcommand,
		evidenceSubcommand, upgradeCopyCommand, "healthcheck"}},
	{"Test benches", []string{"bench", "vector-lab", verifierBacktestSubcommand}},
}

func writeHelp(w io.Writer, lines ...string) int {
	if _, err := io.WriteString(w, strings.Join(lines, "\n")+"\n"); err != nil {
		return 1
	}
	return 0
}

func printCommandList(w io.Writer, commands map[string]commandFunc) int {
	lines := []string{"Usage: pg_sage [run] [options] or pg_sage <command> [options]"}
	seen := map[string]bool{}
	for _, group := range commandGroups {
		lines = append(lines, "\n"+group.title)
		for _, name := range group.names {
			if _, ok := commands[name]; ok {
				seen[name] = true
				lines = append(lines, "  "+name)
			}
		}
	}
	var rest []string
	for name := range commands {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	lines = append(lines, "\nAbout pg_sage")
	for _, name := range rest {
		lines = append(lines, "  "+name)
	}
	lines = append(lines, "\nFor a command's options, use pg_sage <command> --help.")
	return writeHelp(w, lines...)
}

func suggestCommand(input string, commands map[string]commandFunc) string {
	if len(input) < 2 || len(input) > 64 {
		return ""
	}
	best := ""
	distance := 3
	for name := range commands {
		n := commandDistance(strings.ToLower(input), name)
		if n < distance {
			distance, best = n, name
		} else if n == distance {
			best = ""
		}
	}
	return best
}

// The command names are ASCII. The caller bounds input before allocation.
func commandDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		prev := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			prev, row[j+1] = row[j+1], min(row[j]+1, row[j+1]+1, prev+cost)
		}
	}
	return row[len(b)]
}

func printCommandHelp(w io.Writer, name string) int {
	if name == upgradeCopyCommand {
		return copyHelp(w)
	}
	usage := map[string]string{
		"run":            "[--config FILE] [--pg-url URL | --meta-db URL] [--api-addr ADDRESS]",
		"doctor":         "[--config FILE] [--pg-url URL] [--json] [--send-test]",
		"reset-password": "[--email ADDRESS] [--config FILE] [--meta-db URL | --pg-url URL]",
		"config":         "validate [--next] [--write FILE]",
		"version":        "",
		"help":           "",
	}
	flags, found := usage[name]
	if !found {
		flags = "[options]"
	}
	return writeHelp(w, fmt.Sprintf("Usage: pg_sage %s %s", name, flags),
		"Command reference: https://github.com/jasonmassie01/pg_sage/blob/master/docs/cli.md")
}
