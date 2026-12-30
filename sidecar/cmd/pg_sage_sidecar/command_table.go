package main

import (
	"context"
	"fmt"
	"os"
	"strings"
)

type commandFunc func([]string) int

func commandTable() map[string]commandFunc {
	out, errOut := os.Stdout, os.Stderr
	cmds := map[string]commandFunc{
		"run":              nil,
		"reset-password":   func(a []string) int { return resetPasswordCommand(a, out, errOut) },
		"version":          func([]string) int { fmt.Println(versionLine()); return 0 },
		"healthcheck":      func(a []string) int { return runHealthcheck(a, out, errOut) },
		"vector-lab":       func([]string) int { return runVectorLab() },
		"bench":            func(a []string) int { return runBenchCommand(a, out, errOut) },
		pressureSubcommand: runPressureSubcommand,
		doctorSubcommand: func(a []string) int {
			return runDoctorCommand(context.Background(), a, out, errOut)
		},
		evidenceSubcommand: func(a []string) int { return runEvidenceCommand(a, out, errOut) },
		verifierBacktestSubcommand: func(a []string) int {
			return runVerifierBacktestCommand(context.Background(), a, out, errOut)
		},
		lintMigrationSubcommand: runLintCLI,
		upgradeCopyCommand:      func(a []string) int { return runCopy(a, out, errOut) },
	}
	for _, name := range []string{"history", ledgerSubcommand, publishSubcommand} {
		cmds[name] = func(a []string) int { return runTelemetryDSNSubcommand(name, a) }
	}
	for _, name := range []string{"status", planSubcommand, "approve", "apply", "explain", configSubcommand} {
		cmds[name] = func(a []string) int { return run(append([]string{name}, a...), out, errOut) }
	}
	cmds["help"] = func([]string) int {
		return printCommandList(out, cmds)
	}
	return cmds
}

func runLintCLI(args []string) int {
	getenv, err := secretGetenv(lintDSNEnv)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "lint-migration: %v\n", err)
		return lintExitToolError
	}
	return runLintMigration(context.Background(), args, getenv, os.Stdout, os.Stderr)
}

func startupArgs() []string {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "run" {
		return args[1:]
	}
	return args
}

func runSubcommandAndExit() {
	if len(os.Args) < 2 {
		return
	}
	name := os.Args[1]
	switch name {
	case "--help", "-h":
		name = "help"
	case "--version":
		name = "version"
	default:
		if strings.HasPrefix(name, "-") {
			return
		}
	}
	commands := commandTable()
	command, ok := commands[name]
	if !ok {
		fmt.Fprint(os.Stderr, "pg_sage: unknown command.")
		if suggestion := suggestCommand(name, commands); suggestion != "" {
			fmt.Fprintf(os.Stderr, " Did you mean %q?", suggestion)
		}
		fmt.Fprintln(os.Stderr, " Run pg_sage help to see all commands.")
		os.Exit(64)
	}
	if len(os.Args) == 3 && (os.Args[2] == "--help" || os.Args[2] == "-h") {
		os.Exit(printCommandHelp(os.Stdout, name))
	}
	if command != nil {
		os.Exit(command(os.Args[2:]))
	}
}
