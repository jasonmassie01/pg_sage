package main

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDaemonLogsHaveOneFormat(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		var lines bytes.Buffer
		logger := newDaemonLogger(format, &lines)
		logger.WithGroup("db").With("port", 5432).Warn("waiting", "name", "shop")
		old := log.New(daemonWriter{logger}, "", 0)
		old.Print("[ERROR] [api] lost\nconnection")
		entries := strings.Split(strings.TrimSpace(lines.String()), "\n")
		if len(entries) != 2 {
			t.Fatalf("%s: %q", format, entries)
		}
		if format == "text" {
			if !strings.Contains(entries[0], "Z [WARN] [sidecar] waiting db.port=5432 db.name=shop") ||
				!strings.Contains(entries[1], "Z [ERROR] [api] lost connection") {
				t.Fatal(entries)
			}
			continue
		}
		for i, raw := range entries {
			var row struct {
				Time                  time.Time
				Level, Msg, Component string
				Db                    struct {
					Port int
					Name string
				}
			}
			if err := json.Unmarshal([]byte(raw), &row); err != nil || row.Time.IsZero() ||
				row.Time.Location() != time.UTC || row.Msg == "" {
				t.Fatalf("%v: %s", err, raw)
			}
			if i == 0 && (row.Level != "WARN" || row.Db.Port != 5432 || row.Db.Name != "shop") {
				t.Fatal(row)
			}
			if i == 1 && (row.Level != "ERROR" || row.Component != "api") {
				t.Fatal(row)
			}
		}
	}
}

func TestDaemonConcurrentWriters(t *testing.T) {
	var lines bytes.Buffer
	logger := newDaemonLogger("json", &lines)
	var g sync.WaitGroup
	for i := range 32 {
		g.Add(1)
		go func() { defer g.Done(); logger.With("i", i).Log(t.Context(), slog.LevelInfo, "sample") }()
	}
	g.Wait()
	entries := bytes.Split(bytes.TrimSpace(lines.Bytes()), []byte("\n"))
	if len(entries) != 32 {
		t.Fatalf("entries: %d", len(entries))
	}
	for _, line := range entries {
		if !json.Valid(line) || !bytes.Contains(line, []byte("sample")) {
			t.Errorf("broken %q", line)
		}
	}
}

func TestExplainWithoutOptionalFields(t *testing.T) {
	var b bytes.Buffer
	printWhyNot(cliEnv{stdout: &b}, map[string]any{
		"database": "orders", "links": []any{map[string]any{
			"name": "window", "status": "closed", "fix": map[string]any{"kind": "clock", "value": "8pm"},
		}}})
	if strings.Contains(b.String(), "<nil>") || !strings.Contains(b.String(), "8pm") {
		t.Fatal(b.String())
	}
}
