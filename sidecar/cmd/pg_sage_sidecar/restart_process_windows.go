package main

import (
	"os"
	osexec "os/exec"
	"os/signal"
)

// Keep the original console attached and propagate the replacement's
// exit status. Ignore Ctrl+C only after it has inherited the console.
func replaceProcess(path string, args, env []string) error {
	child := osexec.Command(path, args[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = env
	if err := child.Start(); err != nil {
		return err
	}
	signal.Ignore(os.Interrupt)
	if err := child.Wait(); err != nil && child.ProcessState == nil {
		return err
	}
	os.Exit(child.ProcessState.ExitCode())
	return nil
}
