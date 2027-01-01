package main

import (
	"bytes"
	"strings"
	"testing"
)

// No connection on any invocation here. The real executable proof on isolated
// clusters checks the Unix socket protocol and the JSON output together.
func TestUpgradeCopyCommand(t *testing.T) {
	commands := commandTable()
	fn := commands["upgrade-copy"]
	var help bytes.Buffer
	if fn == nil || printCommandList(&help, commands) != 0 ||
		!strings.Contains(help.String(), "\n  upgrade-copy\n") {
		t.Fatal("upgrade-copy missing from the DBA commands")
	}
	help.Reset()
	if printCommandHelp(&help, "upgrade-copy") != 0 {
		t.Fatalf("help failed: %s", help.String())
	}
	for _, word := range []string{"--socket", "--port", "--database", "--source-major",
		"--stable-copy", "--json", "14", "18", "19", "read-only", "isolated", "pg_upgrade"} {
		if !strings.Contains(help.String(), word) {
			t.Errorf("usage missing %q in %q", word, help.String())
		}
	}
	for _, args := range [][]string{nil, {"--json"}, {"--stable-copy", "--source-major", "19"},
		{"--port", "0"}, {"--socket", "relative"}, {"--socket", "a", "extra"}} {
		if code := fn(args); code != 64 {
			t.Errorf("bad options %q exit %d, want EX_USAGE", args, code)
		}
	}
}
