package config

import (
	"os"
	"strings"
	"testing"
)

// Static commands have no shared state. e2e runs the extracted role SQL and
// connects to PostgreSQL with each matching documented password.
func TestSafeQuickstartCommands(t *testing.T) {
	doc := strings.ReplaceAll(readQuickstart(t), "\r\n", "\n")
	readme, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		id   string
		want []string
	}{
		{"role", []string{"CREATE ROLE sage_agent", "GRANT pg_monitor", "GRANT sage_agent TO CURRENT_USER"}},
		{"role-read-all", []string{"GRANT pg_read_all_data"}},
		{"role-read-schema", []string{"GRANT USAGE ON SCHEMA public", "GRANT SELECT ON ALL TABLES"}},
		{"docker-remote", []string{"-p 127.0.0.1:8080:8080", "db.example.com:5432/mydb?sslmode=require"}},
		{"docker-desktop", []string{"-p 127.0.0.1:8080:8080", "host.docker.internal:5432/mydb"}},
		{"docker-linux-local", []string{"--network host", "SAGE_API_ADDR=127.0.0.1:8080"}},
		{"binary-unix", []string{"pg_sage_linux_amd64.tar.gz", "./pg_sage/pg_sage --pg-url"}},
		{"binary-windows", []string{"pg_sage_windows_amd64.zip", `.\pg_sage\pg_sage.exe --pg-url`}},
	} {
		marker := "<!-- test: " + v.id + " -->"
		if strings.Count(doc, marker) != 1 {
			t.Errorf("want one %s", marker)
			continue
		}
		_, after, _ := strings.Cut(doc, marker)
		blocks := strings.SplitN(after, "\x60\x60\x60", 3)
		if len(blocks) != 3 || strings.TrimSpace(blocks[0]) != "" {
			t.Errorf("fence %s", marker)
			continue
		}
		_, code, _ := strings.Cut(blocks[1], "\n")
		if strings.HasPrefix(v.id, "docker-") {
			v.want = append(v.want, "docker run -d --name pg_sage --restart unless-stopped",
				"-v pg_sage_data:/var/lib/pg_sage", "-e SAGE_DATABASE_URL=", "ghcr.io/jasonmassie01/pg_sage:")
			if strings.Contains(code, "8187") || strings.Count(code, "\n") != 1 {
				t.Errorf("unsafe %s", code)
			}
		}
		for _, word := range v.want {
			if !strings.Contains(code, word) {
				t.Errorf("%s lacks %q", marker, word)
			}
		}
		if v.id == "docker-remote" && !strings.Contains(string(readme), strings.TrimSpace(code)) {
			t.Error("README Docker command differs from quickstart")
		}
	}
}
