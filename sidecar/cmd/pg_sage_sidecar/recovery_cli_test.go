package main

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestCommandGroupsAndSuggestions(t *testing.T) {
	commands := commandTable()
	for input, want := range map[string]string{"doctr": "doctor", "xyzzy": "", "": "", strings.Repeat("z", 200): ""} {
		if got := suggestCommand(input, commands); got != want {
			t.Fatalf("input %s: %s", input, got)
		}
	}
	var help bytes.Buffer
	printCommandList(&help, commands)
	for _, name := range []string{"Start", "Everyday", "For DBAs and scripts", "Test benches"} {
		if !strings.Contains(help.String(), name) {
			t.Errorf("missing group %s", name)
		}
	}
	for name := range commands {
		if !slices.Contains(strings.Fields(help.String()), name) {
			t.Errorf("missing command %s", name)
		}
	}
}

func TestRecoverySelectsEmailAndPassesStartupOptions(t *testing.T) {
	for _, tc := range [][]string{
		{"--email", "owner@example.com", "--config", "local.yaml"},
		{"--config", "local.yaml", "--email=owner@example.com"},
	} {
		email, args, err := recoveryArgs(tc)
		if err != nil || email != "owner@example.com" || !slices.Equal(args, []string{"--config", "local.yaml"}) {
			t.Errorf("lost options %q %v %v", email, args, err)
		}
	}
	for _, args := range [][]string{{"--email"}, {"--email="}, {"--email", "--config"}, {"--email=a", "--email=b"}} {
		if _, _, err := recoveryArgs(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestDoctorFromStartupEnvironment(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAGE_CONFIG_PATH", "")
	t.Setenv("SAGE_DATABASE_URL", "postgres://sage@127.0.0.1:15437/shop")
	c, err := loadDoctorConfig(doctorOptions{})
	if err != nil || c.Postgres.DatabaseURL != "postgres://sage@127.0.0.1:15437/shop" {
		t.Fatalf("startup connection was not inherited: %v", err)
	}
}

func TestCommandHelpReportsOutputFailures(t *testing.T) {
	reader, writer := io.Pipe()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if got := printCommandList(writer, commandTable()); got != 1 {
		t.Fatalf("command list to closed pipe returned %d", got)
	}
	if got := printCommandHelp(writer, "doctor"); got != 1 {
		t.Fatalf("doctor help to closed pipe returned %d", got)
	}
	var output bytes.Buffer
	if got := printCommandHelp(&output, "doctor"); got != 0 ||
		!strings.Contains(output.String(), "pg_sage doctor") {
		t.Fatalf("doctor help returned %d: %s", got, output.String())
	}
}
