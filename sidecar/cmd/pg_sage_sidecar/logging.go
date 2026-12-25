package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
)

// logOutput, when set, receives the log lines instead of os.Stderr. Each
// line reads both under logOutputMu, and tests change them only under it
// (setLogOutput, and swapStderr for os.Stderr): runtime workers a test
// started, or that earlier tests left draining, still log meanwhile.
var (
	logOutputMu sync.RWMutex
	logOutput   io.Writer
)

// setLogOutput sends the log lines to w (nil: os.Stderr) and returns the
// previous writer.
func setLogOutput(w io.Writer) io.Writer {
	logOutputMu.Lock()
	defer logOutputMu.Unlock()
	old := logOutput
	logOutput = w
	return old
}

func logInfo(component, msg string, args ...any) { logStructured("INFO", component, msg, args...) }
func logWarn(component, msg string, args ...any) { logStructured("WARN", component, msg, args...) }
func logError(component, msg string, args ...any) {
	logStructured("ERROR", component, msg, args...)
}

func logStructured(level, component, msg string, args ...any) {
	daemonLogger.Log(context.Background(), logLevel(level), fmt.Sprintf(msg, args...), "component", component)
}

func logLevel(level string) slog.Level {
	var l slog.Level
	if l.UnmarshalText([]byte(level)) != nil {
		return slog.LevelInfo
	}
	return l
}

// Initialize once before starting any background worker.
var daemonLogger = newDaemonLogger("text", currentLogSink{})

func configureDaemonLogging(format string) {
	daemonLogger = newDaemonLogger(format, currentLogSink{})
	slog.SetDefault(daemonLogger)
	log.SetFlags(0)
	log.SetOutput(daemonWriter{daemonLogger})
}

type currentLogSink struct{}

func (currentLogSink) Write(b []byte) (int, error) {
	logOutputMu.Lock()
	defer logOutputMu.Unlock()
	if logOutput != nil {
		return logOutput.Write(b)
	}
	return os.Stderr.Write(b)
}

type daemonWriter struct{ logger *slog.Logger }

func (w daemonWriter) Write(b []byte) (int, error) {
	text := strings.TrimRight(string(b), "\r\n")
	level, component := slog.LevelInfo, "sidecar"
	if tag, rest, ok := logTag(text); ok {
		var parsed slog.Level
		if parsed.UnmarshalText([]byte(tag)) == nil {
			level, text = parsed, rest
			if name, tail, ok := logTag(text); ok {
				component, text = name, tail
			}
		}
	}
	w.logger.Log(context.Background(), level, text, "component", component)
	return len(b), nil
}

func logTag(text string) (string, string, bool) {
	rest, ok := strings.CutPrefix(text, "[")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "] ")
}

func logStructuredWrapper(component, msg string, args ...any) {
	switch level := strings.ToUpper(component); level {
	case "DEBUG", "INFO", "WARN", "ERROR":
		logStructured(level, "sidecar", msg, args...)
		return
	}
	logStructured("INFO", component, msg, args...)
}
