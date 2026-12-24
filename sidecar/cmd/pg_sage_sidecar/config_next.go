package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/pg-sage/sidecar/internal/config"
)

func previewNextConfig(file, dst string, env cliEnv) int {
	raw, err := os.ReadFile(file)
	if err != nil {
		_, _ = fmt.Fprintf(env.stderr, "Read configuration file: %v\n", err)
		return configExitError
	}
	check, err := config.CheckFile(file)
	if err != nil || len(check.Problems) != 0 {
		_, _ = fmt.Fprintln(env.stderr, "Fix the settings reported by config validate before migrating.")
		return configExitProblem
	}
	cleaned, notes, err := config.NextConfig(string(raw))
	if err != nil {
		_, _ = fmt.Fprintln(env.stderr, "Cannot safely migrate this file. Review it with config validate.")
		return configExitProblem
	}
	_, _ = fmt.Fprintf(env.stdout, "%d settings to review\n", len(notes))
	for _, note := range notes {
		_, _ = fmt.Fprintf(env.stdout, "%s (%s) — %s\n", note.Key, note.Value, note.Text)
	}
	if dst == "" {
		return configExitOK
	}
	return writeNextConfig(dst, cleaned, env)
}

// Open exclusively to prevent overwriting the source, links or other
// existing files. A cleaned file may still contain operator credentials.
func writeNextConfig(dst, body string, env cliEnv) int {
	file, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		_, _ = fmt.Fprintln(env.stderr, "Choose a new output path. Existing files are never overwritten.")
		return configExitUsage
	}
	if err != nil {
		_, _ = fmt.Fprintf(env.stderr, "Create next configuration: %v\n", err)
		return configExitError
	}
	_, writeErr := file.WriteString(body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		if removeErr := os.Remove(dst); removeErr != nil {
			_, _ = fmt.Fprintf(env.stderr, "Remove incomplete configuration: %v\n", removeErr)
		}
		_, _ = fmt.Fprintf(env.stderr, "Write next configuration: %v\n", err)
		return configExitError
	}
	_, _ = fmt.Fprintf(env.stdout, "Wrote %s. Review it before replacing the original.\n", dst)
	return configExitOK
}
