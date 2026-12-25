package main

import (
	"os"
	"sync"
)

// Capture the pathname while it still refers to the running executable.
// An in-place package upgrade can replace it before a later restart.
var processPath, processPathErr = os.Executable()
var restartOnce sync.Once

func finishRestart() {
	restartOnce.Do(func() {
		if supervisorDeclared(os.Getenv) {
			// Older launchers own their process lifecycle and expect this protocol.
			logInfo("shutdown", "restarting (exit %d)", restartExitCode)
			os.Exit(restartExitCode)
		}
		logInfo("shutdown", "restarting pg_sage")
		if err := replaceProcess(processPath, os.Args, os.Environ()); err != nil {
			logError("shutdown", "restart failed. Start pg_sage again from its host. %v", err)
			os.Exit(1)
		}
	})
}
