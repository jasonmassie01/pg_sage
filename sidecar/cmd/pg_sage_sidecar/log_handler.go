package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

func newDaemonLogger(format string, out io.Writer) *slog.Logger {
	if format == "json" {
		opts := &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if len(groups) == 0 && attr.Key == slog.TimeKey && attr.Value.Kind() == slog.KindTime {
				return slog.Time(attr.Key, attr.Value.Time().UTC())
			}
			return attr
		}}
		return slog.New(slog.NewJSONHandler(out, opts))
	}
	return slog.New(consoleLog{mu: &sync.Mutex{}, out: out, component: "sidecar"})
}

// consoleLog keeps the historical text layout. Each record is a single
// write and all derived loggers for one sink share its lock.
type consoleLog struct {
	mu                        *sync.Mutex
	out                       io.Writer
	component, prefix, fields string
}

func (h consoleLog) Enabled(context.Context, slog.Level) bool { return true }
func (h consoleLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		h.add(a)
	}
	return h
}
func (h consoleLog) WithGroup(name string) slog.Handler {
	if name != "" {
		h.prefix += name + "."
	}
	return h
}
func (h *consoleLog) add(a slog.Attr) {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		prev := h.prefix
		if a.Key != "" {
			h.prefix += a.Key + "."
		}
		for _, sub := range v.Group() {
			h.add(sub)
		}
		h.prefix = prev
		return
	}
	if a.Key == "" && v.Kind() == slog.KindAny && v.Any() == nil {
		return
	}
	text := v.String()
	if h.prefix == "" && a.Key == "component" {
		h.component = text
		return
	}
	if text == "" || strings.ContainsAny(text, " \t\r\n\"") {
		text = strconv.Quote(text)
	}
	h.fields += " " + h.prefix + a.Key + "=" + text
}

var flattenLogLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func (h consoleLog) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool { h.add(a); return true })
	line := fmt.Sprintf("%s [%s] [%s] %s%s", r.Time.UTC().Format(time.RFC3339), r.Level,
		h.component, r.Message, h.fields)
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := fmt.Fprintln(h.out, flattenLogLine.Replace(line))
	return err
}
